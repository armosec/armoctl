package cluster

import (
	"errors"
	"strings"

	"charm.land/lipgloss/v2"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

func newStatusCmd(use string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: "Show how an ECS cluster is connected to ARMO",
		Long: `Show the state of a cluster's connection to ARMO: the CloudFormation stack
(status, launch type, outputs, and failure details if it failed) and how ARMO
sees the cluster (operator status and last keepalive).

Example:
  armoctl ecs cluster status -c arn:aws:ecs:us-east-1:123456789012:cluster/my-cluster`,
		RunE: runStatus,
	}
	cmd.Flags().StringP("cluster", "c", "", "ECS cluster ARN (required)")
	cmd.Flags().String("stack-name", "", "CloudFormation stack name (default: armo-ecs-{cluster-name})")
	_ = cmd.MarkFlagRequired("cluster")
	return cmd
}

func runStatus(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	cluster, err := clusterFromFlag(cmd)
	if err != nil {
		return err
	}
	region := cluster.Region
	stackName, _ := cmd.Flags().GetString("stack-name")
	if stackName == "" {
		stackName = defaultStackName(cluster.ClusterName)
	}

	printARMOStatus(cmd, cluster)

	output, err := DescribeStack(ctx, region, stackName)
	if err != nil {
		var notFound *cftypes.StackNotFoundException
		if errors.As(err, &notFound) {
			cmd.Printf("Stack:      %s (not found; run 'armoctl ecs cluster connect')\n", stackName)
			return nil
		}
		return err
	}

	cmd.Printf("Stack:      %s\n", output.StackName)
	cmd.Printf("Status:     %s\n", colorStatus(output.Status))
	if output.StatusReason != "" {
		cmd.Printf("Reason:     %s\n", output.StatusReason)
	}
	if lt := output.Parameters["LaunchType"]; lt != "" {
		cmd.Printf("Launch:     %s\n", lt)
	}
	cmd.Printf("Created:    %s\n", output.CreationTime.Format("2006-01-02 15:04:05 MST"))
	if output.LastUpdatedTime != nil {
		cmd.Printf("Updated:    %s\n", output.LastUpdatedTime.Format("2006-01-02 15:04:05 MST"))
	}
	if len(output.Outputs) > 0 {
		cmd.Println()
		for _, key := range sortedKeys(output.Outputs) {
			cmd.Printf("%s: %s\n", key, output.Outputs[key])
		}
	}

	// Show failure details if the stack is in a failed/rollback state
	if isFailedStatus(output.Status) {
		events, err := GetFailedEvents(ctx, region, stackName)
		if err == nil && len(events) > 0 {
			cmd.Println()
			cmd.Printf("%s\n", redStyle.Render("Failed Resources:"))
			for _, e := range events {
				cmd.Printf("  - %s (%s)\n", e.LogicalResourceID, e.ResourceType)
				cmd.Printf("    %s\n", e.Reason)
			}
		}

		// The stack's log group is named after the stack.
		logGroup := output.Parameters["CloudWatchLogsGroupName"]
		if logGroup == "" {
			logGroup = stackName
		}
		logs, err := GetRecentLogs(ctx, region, logGroup, 50)
		if err == nil && len(logs) > 0 {
			cmd.Println()
			cmd.Printf("%s\n", redStyle.Render("Recent Logs ("+logGroup+"):"))
			for _, l := range logs {
				cmd.Printf("  %s  %s\n",
					yellowStyle.Render(l.Timestamp.Format("15:04:05")),
					strings.TrimSpace(l.Message),
				)
			}
		}
	}

	return nil
}

// printARMOStatus prints how ARMO sees the cluster. Without credentials, or
// if ARMO cannot be reached, it says so and the stack status is still shown.
func printARMOStatus(cmd *cobra.Command, cluster *ClusterInfo) {
	if viper.GetString("access-key") == "" || viper.GetString("customer-guid") == "" {
		cmd.Printf("ARMO:       unknown (not logged in; run 'armoctl configure')\n")
		return
	}
	state, err := listedCluster(cmd.Context(), apiClient(cmd), cluster.ARN)
	if err != nil {
		cmd.Printf("ARMO:       unknown (%v)\n", err)
		return
	}
	if state == nil {
		cmd.Printf("ARMO:       not registered\n")
		return
	}
	status, _ := state["operatorStatus"].(string)
	if status == "" {
		status = "unknown"
	}
	cmd.Printf("ARMO:       %s", status)
	if last, _ := state["lastKeepAlive"].(string); strings.HasPrefix(last, "0001-") {
		cmd.Printf(" (the operator has not reported yet)")
	} else if last != "" {
		cmd.Printf(" (last keepalive %s)", last)
	}
	cmd.Println()
}

func isFailedStatus(status string) bool {
	return strings.Contains(status, "ROLLBACK") || strings.Contains(status, "FAILED")
}

var (
	greenStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("#00FF00"))
	redStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#FF0000"))
	yellowStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFF00"))
)

func colorStatus(status string) string {
	switch {
	case strings.HasSuffix(status, "_COMPLETE") && !strings.Contains(status, "ROLLBACK"):
		return greenStyle.Render(status)
	case strings.Contains(status, "ROLLBACK") || strings.Contains(status, "FAILED"):
		return redStyle.Render(status)
	case strings.Contains(status, "IN_PROGRESS"):
		return yellowStyle.Render(status)
	default:
		return status
	}
}
