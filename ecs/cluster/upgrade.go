package cluster

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/armosec/armoctl/cmd/cliflags"
	"github.com/armosec/armoctl/internal/safety"
)

func newUpgradeCmd(use string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: "Upgrade the ARMO stack of an ECS cluster to the current template",
		Long: `Update the cluster's ARMO CloudFormation stack to the template ARMO currently
publishes, keeping every stack setting (launch type, networking, credentials).

The image versions are pinned in the template, so this is how the ECS operator
and the node agent are upgraded. If the stack is already on the current
template, nothing changes.

Example:
  armoctl ecs cluster upgrade -c arn:aws:ecs:us-east-1:123456789012:cluster/my-cluster`,
		RunE: runUpgradeCmd,
	}
	cmd.Flags().StringP("cluster", "c", "", "ECS cluster ARN (required)")
	_ = cmd.MarkFlagRequired("cluster")
	return cmd
}

func runUpgradeCmd(cmd *cobra.Command, _ []string) error {
	cluster, err := clusterFromFlag(cmd)
	if err != nil {
		return err
	}
	if err := requireAuth(); err != nil {
		return err
	}
	ctx := cmd.Context()
	stackName := defaultStackName(cluster.ClusterName)

	if _, err := DescribeStack(ctx, cluster.Region, stackName); err != nil {
		return fmt.Errorf("describing stack %q (is the cluster connected? see 'armoctl ecs cluster connect'): %w", stackName, err)
	}

	m := cliflags.ReadMutation(cmd)
	if !m.DryRun {
		cmd.PrintErrf("Upgrading stack %q of cluster %q to ARMO's current template.\n", stackName, cluster.ClusterName)
	}
	return safety.Wrap(ctx, safety.Args{
		Command: "ecs.cluster.upgrade",
		DryRun:  m.DryRun,
		Yes:     m.Yes,
		Tty:     term.IsTerminal(int(os.Stdin.Fd())),
		Stdout:  cmd.OutOrStdout(),
		Stderr:  cmd.ErrOrStderr(),
		Preview: map[string]any{"updateStack": map[string]any{"region": cluster.Region, "stackName": stackName, "template": "from ARMO (current)", "parameters": "kept"}},
		ArgsLog: "clusterARN=" + cluster.ARN,
		Exec: func(ctx context.Context) (any, safety.ExecMeta, error) {
			link, err := getStackLink(ctx, apiClient(cmd), cluster.ARN)
			if err != nil {
				return nil, safety.ExecMeta{}, fmt.Errorf("getting the current template from ARMO: %w", err)
			}
			stack, err := parseStackLink(link)
			if err != nil {
				return nil, safety.ExecMeta{}, err
			}
			changed, err := UpdateStackTemplate(ctx, cluster.Region, stackName, stack.TemplateURL)
			if err != nil {
				return nil, safety.ExecMeta{}, err
			}
			if !changed {
				cmd.PrintErrln("The stack is already on the current template; nothing to upgrade.")
			} else if _, err := WaitForStackUpdate(ctx, cluster.Region, stackName, progressPrinter(cmd)); err != nil {
				return nil, safety.ExecMeta{}, err
			}
			return map[string]any{"clusterARN": cluster.ARN, "stackName": stackName, "upgraded": changed}, safety.ExecMeta{URL: "GET " + accountsECSPath}, nil
		},
	})
}
