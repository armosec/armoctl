package cluster

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/armosec/armoctl/cmd/cliflags"
	"github.com/armosec/armoctl/internal/safety"
)

func newConnectCmd(use string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: "Connect an ECS cluster to ARMO (register it and deploy the ARMO stack)",
		Long: `Connect an ECS cluster to the ARMO Platform, the same way the ARMO UI does.

It registers the cluster with ARMO (so it shows on the Accounts page), grants
your AWS account pull access to ARMO's images, and creates ARMO's
CloudFormation stack in the cluster's account and region:

  EC2 clusters      the ECS operator and the node agent
  Fargate clusters  the ECS operator only (as a Fargate task)

The launch type is detected: a cluster with no container instances and no EC2
capacity provider is treated as Fargate (pass --launch-type EC2 for an EC2
cluster that has no instances yet). On Fargate the operator task needs
subnets; they are copied from a service already running in the cluster and
shown before anything is created. Use the flags to override.

The operator needs outbound internet access (a public IP or a NAT gateway).

Examples:
  armoctl ecs cluster connect -c arn:aws:ecs:us-east-1:123456789012:cluster/my-cluster

  # See what would happen, without changing anything
  armoctl ecs cluster connect -c <cluster-arn> --dry-run

  # Fargate with explicit networking and stack tags
  armoctl ecs cluster connect -c <cluster-arn> --launch-type FARGATE \
    --subnets subnet-0abc,subnet-0def --security-groups sg-0123 \
    --tags Owner=me,Team=platform --yes`,
		RunE: runConnectCmd,
	}
	cmd.Flags().StringP("cluster", "c", "", "ECS cluster ARN (required)")
	cmd.Flags().String("launch-type", "", "EC2 or FARGATE (default: detected from the cluster)")
	cmd.Flags().StringSlice("subnets", nil, "Fargate: subnet IDs for the operator task (default: copied from a service in the cluster)")
	cmd.Flags().StringSlice("security-groups", nil, "Fargate: security group IDs for the operator task (default: copied, or the VPC default group)")
	cmd.Flags().String("assign-public-ip", "", "Fargate: ENABLED or DISABLED (default: copied, or ENABLED)")
	cmd.Flags().StringToString("tags", nil, "Tags for the CloudFormation stack and its resources (key=value,...)")
	_ = cmd.MarkFlagRequired("cluster")
	return cmd
}

// connectPlan is what connect will do, decided before anything is changed.
type connectPlan struct {
	Cluster    *ClusterInfo
	LaunchType string
	Networking *Networking // nil for EC2
	Tags       map[string]string
}

// stackParams returns the stack parameters armoctl adds to the ones in
// ARMO's stack link.
func (p connectPlan) stackParams() map[string]string {
	params := map[string]string{"LaunchType": p.LaunchType}
	if p.LaunchType == LaunchTypeFargate && p.Networking != nil {
		params["FargateSubnetIds"] = strings.Join(p.Networking.Subnets, ",")
		params["FargateSecurityGroupIds"] = strings.Join(p.Networking.SecurityGroups, ",")
		params["FargateAssignPublicIp"] = p.Networking.AssignPublicIP
	}
	return params
}

// preview is the dry-run output: the calls connect would make. It holds no
// secret (the access key only arrives with the stack link, after registering).
func (p connectPlan) preview() map[string]any {
	return map[string]any{
		"register": map[string]any{"method": "POST", "url": accountsECSPath, "body": map[string]string{"clusterARN": p.Cluster.ARN}},
		"createStack": map[string]any{
			"region":             p.Cluster.Region,
			"stackName":          defaultStackName(p.Cluster.ClusterName),
			"template":           "from ARMO (the template the ARMO UI launches)",
			"parameters":         p.stackParams(),
			"parametersFromARMO": "cluster, credentials and image settings, added when the cluster is registered",
			"tags":               p.Tags,
		},
	}
}

func (p connectPlan) print(cmd *cobra.Command) {
	cmd.PrintErrln("Connecting ECS cluster to ARMO:")
	cmd.PrintErrf("  Cluster:      %s\n", p.Cluster.ClusterName)
	cmd.PrintErrf("  Region:       %s\n", p.Cluster.Region)
	cmd.PrintErrf("  Stack:        %s\n", defaultStackName(p.Cluster.ClusterName))
	if p.LaunchType == LaunchTypeFargate {
		cmd.PrintErrln("  Launch type:  FARGATE (ECS operator only)")
		n := p.Networking
		cmd.PrintErrf("  Networking:   from %s\n", n.Source)
		cmd.PrintErrf("    Subnets:          %s\n", strings.Join(n.Subnets, ", "))
		sgs := strings.Join(n.SecurityGroups, ", ")
		if sgs == "" {
			sgs = "(VPC default security group)"
		}
		cmd.PrintErrf("    Security groups:  %s\n", sgs)
		cmd.PrintErrf("    Assign public IP: %s\n", n.AssignPublicIP)
	} else {
		cmd.PrintErrln("  Launch type:  EC2 (ECS operator and node agent)")
	}
	if len(p.Tags) > 0 {
		cmd.PrintErrf("  Tags:         %s\n", formatTags(p.Tags))
	}
	cmd.PrintErrln()
}

func formatTags(tags map[string]string) string {
	parts := make([]string, 0, len(tags))
	for _, k := range sortedKeys(tags) {
		parts = append(parts, k+"="+tags[k])
	}
	return strings.Join(parts, ", ")
}

// buildConnectPlan decides launch type and networking from the flags and,
// where they leave it open, from the cluster itself. It only reads.
func buildConnectPlan(ctx context.Context, api ecsAPI, cluster *ClusterInfo, launchType string, subnets, securityGroups []string, assignPublicIP string, tags map[string]string) (*connectPlan, error) {
	launchType = strings.ToUpper(launchType)
	switch launchType {
	case "":
		detected, err := detectLaunchType(ctx, api, cluster.ARN)
		if err != nil {
			return nil, err
		}
		launchType = detected
	case LaunchTypeEC2, LaunchTypeFargate:
	default:
		return nil, fmt.Errorf("--launch-type must be EC2 or FARGATE, got %q", launchType)
	}

	plan := &connectPlan{Cluster: cluster, LaunchType: launchType, Tags: tags}
	if launchType == LaunchTypeEC2 {
		if len(subnets) > 0 || len(securityGroups) > 0 || assignPublicIP != "" {
			return nil, fmt.Errorf("--subnets, --security-groups and --assign-public-ip only apply to Fargate; this cluster is being connected as EC2 (pass --launch-type FARGATE to override)")
		}
		return plan, nil
	}

	var detected *Networking
	if len(subnets) == 0 {
		var err error
		if detected, err = detectNetworking(ctx, api, cluster.ARN); err != nil {
			return nil, err
		}
	}
	networking, err := resolveNetworking(detected, subnets, securityGroups, strings.ToUpper(assignPublicIP))
	if err != nil {
		return nil, err
	}
	plan.Networking = networking
	return plan, nil
}

// connectDeps are the side effects of connect, injectable for tests.
type connectDeps struct {
	register    func(ctx context.Context, clusterARN string) (link string, created bool, err error)
	deregister  func(ctx context.Context, clusterARN string) error
	createStack func(ctx context.Context, in StackInput) error
	stackExists func(ctx context.Context, region, stackName string) (bool, error)
	waitStack   func(ctx context.Context, region, stackName string) (*StackOutput, error)
	logf        func(format string, args ...any)
}

// runConnect registers the cluster and creates the stack. If this run
// registered the cluster and no stack came of it (registration, stack link
// or stack creation failed), the registration is removed again so no
// never-connected cluster is left on the Accounts page. When the outcome of
// a started stack is unknown (interrupted, AWS unreachable), the
// registration stays: CloudFormation may still complete the stack.
func runConnect(ctx context.Context, d connectDeps, plan *connectPlan) (result map[string]any, err error) {
	link, created, err := d.register(ctx, plan.Cluster.ARN)
	undo := true
	defer func() {
		if err == nil || !created || !undo {
			return
		}
		// The command's context may be the reason for the failure (Ctrl-C).
		if derr := d.deregister(context.WithoutCancel(ctx), plan.Cluster.ARN); derr != nil {
			d.logf("Could not remove the cluster registration from ARMO: %v\n", derr)
			return
		}
		d.logf("Removed the cluster registration from ARMO (it was created by this run).\n")
	}()
	if err != nil {
		return nil, err
	}
	if created {
		d.logf("Registered cluster with ARMO and granted image pull access\n")
	} else {
		d.logf("Cluster is already registered with ARMO\n")
	}

	stack, err := parseStackLink(link)
	if err != nil {
		return nil, err
	}
	params := make(map[string]string, len(stack.Params)+4)
	for k, v := range stack.Params {
		params[k] = v
	}
	for k, v := range plan.stackParams() {
		params[k] = v
	}

	in := StackInput{Region: plan.Cluster.Region, StackName: stack.StackName, TemplateURL: stack.TemplateURL, Params: params, Tags: plan.Tags}
	if err := d.createStack(ctx, in); err != nil {
		// The request may have reached CloudFormation even though it came
		// back as an error (timeout, interrupted). Only a create that left
		// no stack behind is safe to undo.
		if exists, checkErr := d.stackExists(context.WithoutCancel(ctx), in.Region, in.StackName); checkErr != nil || exists {
			undo = false
			return nil, fmt.Errorf("%w\nThe stack may still have been created; run 'armoctl ecs cluster status -c %s'", err, plan.Cluster.ARN)
		}
		return nil, err
	}
	d.logf("Stack %s creation started. Waiting for completion...\n", stack.StackName)

	out, err := d.waitStack(ctx, in.Region, in.StackName)
	if err != nil {
		var failed *StackFailedError
		if !errors.As(err, &failed) {
			undo = false
			return nil, fmt.Errorf("stopped waiting for stack %s, which CloudFormation may still be creating: %w\nRun 'armoctl ecs cluster status -c %s' to see how it ended", in.StackName, err, plan.Cluster.ARN)
		}
		return nil, fmt.Errorf("%w\nRun 'armoctl ecs cluster status -c %s' for details, then 'armoctl ecs cluster disconnect -c %s' to remove the failed stack", err, plan.Cluster.ARN, plan.Cluster.ARN)
	}

	return map[string]any{
		"clusterARN": plan.Cluster.ARN,
		"stackName":  in.StackName,
		"launchType": plan.LaunchType,
		"registered": created,
		"outputs":    out.Outputs,
	}, nil
}

func runConnectCmd(cmd *cobra.Command, _ []string) error {
	cluster, err := clusterFromFlag(cmd)
	if err != nil {
		return err
	}
	if err := requireAuth(); err != nil {
		return err
	}
	ctx := cmd.Context()

	launchType, _ := cmd.Flags().GetString("launch-type")
	subnets, _ := cmd.Flags().GetStringSlice("subnets")
	securityGroups, _ := cmd.Flags().GetStringSlice("security-groups")
	assignPublicIP, _ := cmd.Flags().GetString("assign-public-ip")
	tags, _ := cmd.Flags().GetStringToString("tags")

	ecsClient, err := newECSClient(ctx, cluster.Region)
	if err != nil {
		return err
	}
	plan, err := buildConnectPlan(ctx, ecsClient, cluster, launchType, subnets, securityGroups, assignPublicIP, tags)
	if err != nil {
		return err
	}

	// Stop before any write if the cluster already has its stack.
	stackName := defaultStackName(cluster.ClusterName)
	exists, err := StackExists(ctx, cluster.Region, stackName)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("stack %q already exists: the cluster is already connected, or an earlier attempt failed. See 'armoctl ecs cluster status -c %s'; use 'upgrade' to update it or 'disconnect' to remove it", stackName, cluster.ARN)
	}

	m := cliflags.ReadMutation(cmd)
	if !m.DryRun {
		plan.print(cmd)
	}

	client := apiClient(cmd)
	deps := connectDeps{
		register: func(ctx context.Context, clusterARN string) (string, bool, error) {
			return registerCluster(ctx, client, clusterARN, registerTimeout, registerInterval)
		},
		deregister: func(ctx context.Context, clusterARN string) error {
			return deregisterCluster(ctx, client, clusterARN)
		},
		createStack: CreateStack,
		stackExists: StackExists,
		waitStack: func(ctx context.Context, region, stackName string) (*StackOutput, error) {
			return WaitForStackCreate(ctx, region, stackName, progressPrinter(cmd))
		},
		logf: cmd.PrintErrf,
	}

	return safety.Wrap(ctx, safety.Args{
		Command: "ecs.cluster.connect",
		DryRun:  m.DryRun,
		Yes:     m.Yes,
		Tty:     term.IsTerminal(int(os.Stdin.Fd())),
		Stdout:  cmd.OutOrStdout(),
		Stderr:  cmd.ErrOrStderr(),
		Preview: plan.preview(),
		ArgsLog: "clusterARN=" + cluster.ARN + " launchType=" + plan.LaunchType,
		Exec: func(ctx context.Context) (any, safety.ExecMeta, error) {
			result, err := runConnect(ctx, deps, plan)
			if err != nil {
				return nil, safety.ExecMeta{}, err
			}
			cmd.PrintErrln("\nCluster connected. It shows as connected on the ARMO Accounts page within a couple of minutes.")
			return result, safety.ExecMeta{URL: "POST " + accountsECSPath}, nil
		},
	})
}
