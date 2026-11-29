// Package cluster connects an ECS cluster to ARMO: it registers the cluster
// and deploys ARMO's CloudFormation stack (the ECS operator, plus the node
// agent on EC2 clusters), the same way the ARMO UI does.
package cluster

import (
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/armosec/armoctl/cmd/cliclient"
	"github.com/armosec/armoctl/internal/apiclient"
	"github.com/armosec/armoctl/internal/config"
)

// StackNamePrefix is the prefix of the CloudFormation stack ARMO names for a
// cluster (the backend puts the full name in the stack link).
const StackNamePrefix = "armo-ecs-"

// ClusterCmd is `armoctl ecs cluster`.
var ClusterCmd = &cobra.Command{
	Use:   "cluster",
	Short: "Connect an ECS cluster to ARMO",
	Long: `Connect an ECS cluster to the ARMO Platform, and manage that connection.

Connecting registers the cluster with ARMO and deploys ARMO's CloudFormation
stack into it, the same stack the ARMO UI launches: the ECS operator, plus the
node agent on EC2 clusters. Runtime detection for Fargate tasks is a separate
step: see 'armoctl ecs patch'.`,
}

// OperatorCmd is the former name of ClusterCmd, kept as a hidden alias.
var OperatorCmd = &cobra.Command{
	Use:        "operator",
	Short:      "Deprecated: use 'armoctl ecs cluster'",
	Hidden:     true,
	Deprecated: "use 'armoctl ecs cluster connect|disconnect|status|upgrade'",
}

func init() {
	ClusterCmd.AddCommand(newConnectCmd("connect"), newDisconnectCmd("disconnect"), newStatusCmd("status"), newUpgradeCmd("upgrade"))
	// Cobra prints the notice of the command that runs, so each alias carries its own.
	for newName, alias := range map[string]*cobra.Command{
		"connect":    newConnectCmd("install"),
		"disconnect": newDisconnectCmd("uninstall"),
		"status":     newStatusCmd("status"),
		"upgrade":    newUpgradeCmd("upgrade"),
	} {
		alias.Deprecated = "use 'armoctl ecs cluster " + newName + "'"
		if newName == "disconnect" || newName == "status" {
			// These default to the new stack name; stacks created by the
			// former 'operator install' are named armo-operator-<cluster>.
			alias.Deprecated += ". For a stack created by an older armoctl, pass --stack-name armo-operator-<cluster-name>"
		}
		OperatorCmd.AddCommand(alias)
	}
}

// ClusterInfo contains parsed information from an ECS cluster ARN.
type ClusterInfo struct {
	ARN         string
	Region      string
	AccountID   string
	ClusterName string
}

// parseClusterARN extracts region and cluster name from an ECS cluster ARN.
// ARN format: arn:aws:ecs:<region>:<account>:cluster/<cluster-name>
func parseClusterARN(clusterARN string) (*ClusterInfo, error) {
	parsed, err := arn.Parse(clusterARN)
	if err != nil {
		return nil, fmt.Errorf("invalid ARN: %w", err)
	}
	if parsed.Service != "ecs" {
		return nil, fmt.Errorf("expected ECS ARN, got service %q", parsed.Service)
	}
	if !strings.HasPrefix(parsed.Resource, "cluster/") {
		return nil, fmt.Errorf("expected cluster ARN, got resource %q", parsed.Resource)
	}
	clusterName := strings.TrimPrefix(parsed.Resource, "cluster/")
	if clusterName == "" {
		return nil, fmt.Errorf("cluster name is empty in ARN")
	}
	return &ClusterInfo{
		ARN:         clusterARN,
		Region:      parsed.Region,
		AccountID:   parsed.AccountID,
		ClusterName: clusterName,
	}, nil
}

// clusterFromFlag reads and parses the required --cluster flag.
func clusterFromFlag(cmd *cobra.Command) (*ClusterInfo, error) {
	clusterARN, _ := cmd.Flags().GetString("cluster")
	cluster, err := parseClusterARN(clusterARN)
	if err != nil {
		return nil, fmt.Errorf("invalid cluster ARN: %w", err)
	}
	return cluster, nil
}

// defaultStackName returns the stack name ARMO uses for a cluster.
func defaultStackName(clusterName string) string {
	return StackNamePrefix + clusterName
}

// requireAuth checks credentials, prompting interactively if missing.
func requireAuth() error {
	return config.RequireAuth()
}

// apiClient returns the ARMO API client for cmd; a variable so tests can stub it.
var apiClient = func(cmd *cobra.Command) *apiclient.Client {
	return cliclient.Default(viper.GetString)(cmd)
}

// progressPrinter prints each new stack status once.
func progressPrinter(cmd *cobra.Command) func(status string) {
	last := ""
	return func(status string) {
		if status != last {
			cmd.PrintErrf("  Status: %s\n", status)
			last = status
		}
	}
}
