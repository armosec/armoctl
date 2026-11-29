package cluster

import (
	"context"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/armosec/armoctl/cmd/cliflags"
	"github.com/armosec/armoctl/internal/safety"
)

func newDisconnectCmd(use string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: "Disconnect an ECS cluster from ARMO (delete the stack and the registration)",
		Long: `Disconnect an ECS cluster from the ARMO Platform.

It deletes ARMO's CloudFormation stack (services, task definitions and IAM
roles it created) and removes the cluster from the ARMO Accounts page, waiting
until ARMO no longer lists it. Either half is skipped if it is already gone. Task definitions patched with
'armoctl ecs patch' are not touched.

Examples:
  armoctl ecs cluster disconnect -c arn:aws:ecs:us-east-1:123456789012:cluster/my-cluster

  # Without the confirmation prompt
  armoctl ecs cluster disconnect -c <cluster-arn> --yes`,
		RunE: runDisconnectCmd,
	}
	cmd.Flags().StringP("cluster", "c", "", "ECS cluster ARN (required)")
	cmd.Flags().String("stack-name", "", "CloudFormation stack name (default: armo-ecs-{cluster-name})")
	_ = cmd.MarkFlagRequired("cluster")
	return cmd
}

// disconnectDeps are the side effects of disconnect, injectable for tests.
type disconnectDeps struct {
	stackExists func(ctx context.Context, region, stackName string) (bool, error)
	deleteStack func(ctx context.Context, region, stackName string) error
	deregister  func(ctx context.Context, clusterARN string) (bool, error)
	logf        func(format string, args ...any)
}

// runDisconnect deletes the stack first: while the operator still runs, its
// keepalive would register the cluster again.
func runDisconnect(ctx context.Context, d disconnectDeps, cluster *ClusterInfo, stackName string) (map[string]any, error) {
	exists, err := d.stackExists(ctx, cluster.Region, stackName)
	if err != nil {
		return nil, err
	}
	if exists {
		d.logf("Deleting stack %q...\n", stackName)
		if err := d.deleteStack(ctx, cluster.Region, stackName); err != nil {
			return nil, err
		}
	} else {
		d.logf("Stack %q not found; nothing to delete.\n", stackName)
	}

	deregistered, err := d.deregister(ctx, cluster.ARN)
	if err != nil {
		return nil, err
	}
	if deregistered {
		d.logf("Removed the cluster from ARMO.\n")
	} else {
		d.logf("The cluster was not registered with ARMO.\n")
	}
	return map[string]any{"clusterARN": cluster.ARN, "stackName": stackName, "stackDeleted": exists, "deregistered": deregistered}, nil
}

func runDisconnectCmd(cmd *cobra.Command, _ []string) error {
	cluster, err := clusterFromFlag(cmd)
	if err != nil {
		return err
	}
	if err := requireAuth(); err != nil {
		return err
	}
	stackName, _ := cmd.Flags().GetString("stack-name")
	if stackName == "" {
		stackName = defaultStackName(cluster.ClusterName)
	}

	client := apiClient(cmd)
	deps := disconnectDeps{
		stackExists: StackExists,
		deleteStack: func(ctx context.Context, region, stackName string) error {
			if err := DeleteStack(ctx, region, stackName); err != nil {
				return err
			}
			return WaitForStackDelete(ctx, region, stackName, progressPrinter(cmd))
		},
		deregister: func(ctx context.Context, clusterARN string) (bool, error) {
			return deregisterAndWait(ctx, client, clusterARN, registerTimeout, registerInterval)
		},
		logf: cmd.PrintErrf,
	}

	m := cliflags.ReadMutation(cmd)
	if !m.DryRun {
		cmd.PrintErrf("This deletes the CloudFormation stack %q and removes cluster %q from ARMO.\n", stackName, cluster.ClusterName)
	}
	return safety.Wrap(cmd.Context(), safety.Args{
		Command: "ecs.cluster.disconnect",
		DryRun:  m.DryRun,
		Yes:     m.Yes,
		Tty:     term.IsTerminal(int(os.Stdin.Fd())),
		Stdout:  cmd.OutOrStdout(),
		Stderr:  cmd.ErrOrStderr(),
		Preview: map[string]any{
			"deleteStack": map[string]any{"region": cluster.Region, "stackName": stackName},
			"deregister":  map[string]any{"method": "DELETE", "url": accountsECSPath, "body": map[string]string{"clusterARN": cluster.ARN}},
		},
		ArgsLog: "clusterARN=" + cluster.ARN,
		Exec: func(ctx context.Context) (any, safety.ExecMeta, error) {
			result, err := runDisconnect(ctx, deps, cluster, stackName)
			if err != nil {
				return nil, safety.ExecMeta{}, err
			}
			return result, safety.ExecMeta{URL: "DELETE " + accountsECSPath}, nil
		},
	})
}
