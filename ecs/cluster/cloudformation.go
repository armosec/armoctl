package cluster

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
)

// StackInput is everything needed to create the ARMO stack for a cluster:
// the template and parameters ARMO returned in the stack link, plus the
// launch type parameters and tags armoctl adds.
type StackInput struct {
	Region      string
	StackName   string
	TemplateURL string
	Params      map[string]string
	Tags        map[string]string
}

// StackOutput contains the outputs from a CloudFormation stack.
type StackOutput struct {
	StackName       string
	Status          string
	StatusReason    string
	CreationTime    time.Time
	LastUpdatedTime *time.Time
	// Outputs and Parameters are the stack's outputs and parameter values by key.
	Outputs    map[string]string
	Parameters map[string]string
}

// newCFClient creates a CloudFormation client for the specified region.
func newCFClient(ctx context.Context, region string) (*cloudformation.Client, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("loading AWS config: %w", err)
	}
	return cloudformation.NewFromConfig(cfg), nil
}

// StackFailedError reports a stack that reached a terminal failed status.
// Any other error from waiting (interrupted, AWS not reachable) leaves the
// outcome unknown: CloudFormation may still complete the stack.
type StackFailedError struct {
	Status string
	Reason string
}

func (e *StackFailedError) Error() string {
	return fmt.Sprintf("stack creation failed: %s - %s", e.Status, e.Reason)
}

// managedByTagKey marks stacks armoctl created.
const managedByTagKey = "armo.io/managed-by"

// buildCreateStackInput turns in into the CloudFormation request. Parameters
// and tags are sorted by key so the request is stable.
func buildCreateStackInput(in StackInput) *cloudformation.CreateStackInput {
	params := make([]cftypes.Parameter, 0, len(in.Params))
	for _, key := range sortedKeys(in.Params) {
		params = append(params, cftypes.Parameter{ParameterKey: aws.String(key), ParameterValue: aws.String(in.Params[key])})
	}

	// The managed-by tag is armoctl's own: a user tag cannot replace it.
	tagValues := make(map[string]string, len(in.Tags)+1)
	for k, v := range in.Tags {
		tagValues[k] = v
	}
	tagValues[managedByTagKey] = "armoctl"
	tags := make([]cftypes.Tag, 0, len(tagValues))
	for _, key := range sortedKeys(tagValues) {
		tags = append(tags, cftypes.Tag{Key: aws.String(key), Value: aws.String(tagValues[key])})
	}

	return &cloudformation.CreateStackInput{
		StackName:    aws.String(in.StackName),
		TemplateURL:  aws.String(in.TemplateURL),
		Parameters:   params,
		Capabilities: []cftypes.Capability{cftypes.CapabilityCapabilityNamedIam},
		Tags:         tags,
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// CreateStack creates the ARMO CloudFormation stack for a cluster.
func CreateStack(ctx context.Context, in StackInput) error {
	client, err := newCFClient(ctx, in.Region)
	if err != nil {
		return err
	}

	exists, err := stackExists(ctx, client, in.StackName)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("stack %q already exists; run 'armoctl ecs cluster disconnect' first, or 'armoctl ecs cluster upgrade' to update it", in.StackName)
	}

	declared, err := templateParameters(ctx, client, in.TemplateURL)
	if err != nil {
		return err
	}
	in.Params = filterParams(in.Params, declared)

	if _, err := client.CreateStack(ctx, buildCreateStackInput(in)); err != nil {
		return fmt.Errorf("creating stack: %w", err)
	}
	return nil
}

// templateParameters returns the parameters the template declares.
func templateParameters(ctx context.Context, client *cloudformation.Client, templateURL string) (map[string]bool, error) {
	out, err := client.GetTemplateSummary(ctx, &cloudformation.GetTemplateSummaryInput{TemplateURL: aws.String(templateURL)})
	if err != nil {
		return nil, fmt.Errorf("reading ARMO's stack template: %w", err)
	}
	declared := make(map[string]bool, len(out.Parameters))
	for _, p := range out.Parameters {
		declared[aws.ToString(p.ParameterKey)] = true
	}
	return declared, nil
}

// filterParams drops the parameters the template does not declare. ARMO's
// stack link carries some the template ignores; the CloudFormation console
// skips those silently, the API rejects the whole request.
func filterParams(params map[string]string, declared map[string]bool) map[string]string {
	out := make(map[string]string, len(params))
	for k, v := range params {
		if declared[k] {
			out[k] = v
		}
	}
	return out
}

// StackExists reports whether the stack exists (and is not deleted).
func StackExists(ctx context.Context, region, stackName string) (bool, error) {
	client, err := newCFClient(ctx, region)
	if err != nil {
		return false, err
	}
	return stackExists(ctx, client, stackName)
}

// WaitForStackCreate waits for the stack creation to complete.
// It calls the progress callback with status updates.
func WaitForStackCreate(ctx context.Context, region, stackName string, progress func(status string)) (*StackOutput, error) {
	client, err := newCFClient(ctx, region)
	if err != nil {
		return nil, err
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			output, err := describeStack(ctx, client, stackName)
			if err != nil {
				return nil, err
			}

			if progress != nil {
				progress(output.Status)
			}

			switch output.Status {
			case string(cftypes.StackStatusCreateComplete):
				return output, nil
			case string(cftypes.StackStatusCreateFailed),
				string(cftypes.StackStatusRollbackComplete),
				string(cftypes.StackStatusRollbackFailed):
				reason := output.StatusReason
				if reason == "" {
					reason = "check CloudFormation console for details"
				}
				return output, &StackFailedError{Status: output.Status, Reason: reason}
			}
			// Still in progress, continue waiting
		}
	}
}

// DeleteStack deletes a CloudFormation stack.
func DeleteStack(ctx context.Context, region, stackName string) error {
	client, err := newCFClient(ctx, region)
	if err != nil {
		return err
	}

	// Check if stack exists
	exists, err := stackExists(ctx, client, stackName)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("stack %q not found", stackName)
	}

	_, err = client.DeleteStack(ctx, &cloudformation.DeleteStackInput{
		StackName: aws.String(stackName),
	})
	if err != nil {
		return fmt.Errorf("deleting stack: %w", err)
	}

	return nil
}

// WaitForStackDelete waits for the stack deletion to complete.
func WaitForStackDelete(ctx context.Context, region, stackName string, progress func(status string)) error {
	client, err := newCFClient(ctx, region)
	if err != nil {
		return err
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			output, err := describeStack(ctx, client, stackName)
			if err != nil {
				// Stack not found means deletion is complete
				var notFound *cftypes.StackNotFoundException
				if errors.As(err, &notFound) {
					return nil
				}
				return err
			}

			if progress != nil {
				progress(output.Status)
			}

			switch output.Status {
			case string(cftypes.StackStatusDeleteComplete):
				return nil
			case string(cftypes.StackStatusDeleteFailed):
				reason := output.StatusReason
				if reason == "" {
					reason = "check CloudFormation console for details"
				}
				return fmt.Errorf("stack deletion failed: %s", reason)
			}
			// Still in progress, continue waiting
		}
	}
}

// DescribeStack returns information about a CloudFormation stack.
func DescribeStack(ctx context.Context, region, stackName string) (*StackOutput, error) {
	client, err := newCFClient(ctx, region)
	if err != nil {
		return nil, err
	}
	return describeStack(ctx, client, stackName)
}

// stackExists checks if a CloudFormation stack exists and is not deleted.
func stackExists(ctx context.Context, client *cloudformation.Client, stackName string) (bool, error) {
	output, err := client.DescribeStacks(ctx, &cloudformation.DescribeStacksInput{
		StackName: aws.String(stackName),
	})
	if err != nil {
		var notFound *cftypes.StackNotFoundException
		if errors.As(err, &notFound) {
			return false, nil
		}
		// Check for "does not exist" in error message (sometimes returned instead of typed error)
		if isStackNotFoundError(err) {
			return false, nil
		}
		return false, fmt.Errorf("describing stack: %w", err)
	}

	if len(output.Stacks) == 0 {
		return false, nil
	}

	// Check if stack is in a deleted state
	status := output.Stacks[0].StackStatus
	if status == cftypes.StackStatusDeleteComplete {
		return false, nil
	}

	return true, nil
}

// isStackNotFoundError checks if the error indicates a stack was not found.
func isStackNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	errMsg := err.Error()
	return strings.Contains(errMsg, "does not exist") || strings.Contains(errMsg, "not found")
}

// describeStack returns information about a CloudFormation stack.
func describeStack(ctx context.Context, client *cloudformation.Client, stackName string) (*StackOutput, error) {
	output, err := client.DescribeStacks(ctx, &cloudformation.DescribeStacksInput{
		StackName: aws.String(stackName),
	})
	if err != nil {
		var notFound *cftypes.StackNotFoundException
		if errors.As(err, &notFound) {
			return nil, notFound
		}
		if isStackNotFoundError(err) {
			return nil, &cftypes.StackNotFoundException{Message: aws.String("stack not found")}
		}
		return nil, fmt.Errorf("describing stack: %w", err)
	}

	if len(output.Stacks) == 0 {
		return nil, &cftypes.StackNotFoundException{Message: aws.String("stack not found")}
	}

	stack := output.Stacks[0]
	result := &StackOutput{
		StackName:    aws.ToString(stack.StackName),
		Status:       string(stack.StackStatus),
		StatusReason: aws.ToString(stack.StackStatusReason),
	}

	if stack.CreationTime != nil {
		result.CreationTime = *stack.CreationTime
	}
	if stack.LastUpdatedTime != nil {
		result.LastUpdatedTime = stack.LastUpdatedTime
	}

	result.Outputs = make(map[string]string, len(stack.Outputs))
	for _, out := range stack.Outputs {
		result.Outputs[aws.ToString(out.OutputKey)] = aws.ToString(out.OutputValue)
	}
	result.Parameters = make(map[string]string, len(stack.Parameters))
	for _, p := range stack.Parameters {
		result.Parameters[aws.ToString(p.ParameterKey)] = aws.ToString(p.ParameterValue)
	}

	return result, nil
}

// StackEvent represents a single CloudFormation stack event.
type StackEvent struct {
	LogicalResourceID string
	ResourceType      string
	Status            string
	Reason            string
}

// GetFailedEvents returns stack events with CREATE_FAILED or UPDATE_FAILED status.
func GetFailedEvents(ctx context.Context, region, stackName string) ([]StackEvent, error) {
	client, err := newCFClient(ctx, region)
	if err != nil {
		return nil, err
	}

	output, err := client.DescribeStackEvents(ctx, &cloudformation.DescribeStackEventsInput{
		StackName: aws.String(stackName),
	})
	if err != nil {
		return nil, fmt.Errorf("describing stack events: %w", err)
	}

	var failed []StackEvent
	for _, event := range output.StackEvents {
		status := string(event.ResourceStatus)
		if status == string(cftypes.ResourceStatusCreateFailed) || status == string(cftypes.ResourceStatusUpdateFailed) {
			failed = append(failed, StackEvent{
				LogicalResourceID: aws.ToString(event.LogicalResourceId),
				ResourceType:      aws.ToString(event.ResourceType),
				Status:            status,
				Reason:            aws.ToString(event.ResourceStatusReason),
			})
		}
	}

	return failed, nil
}

// ForceNewDeployment forces a new deployment of an ECS service, pulling the latest image.
func ForceNewDeployment(ctx context.Context, region, cluster, serviceName string) error {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return fmt.Errorf("loading AWS config: %w", err)
	}

	client := ecs.NewFromConfig(cfg)
	_, err = client.UpdateService(ctx, &ecs.UpdateServiceInput{
		Cluster:            aws.String(cluster),
		Service:            aws.String(serviceName),
		ForceNewDeployment: true,
	})
	if err != nil {
		return fmt.Errorf("forcing new deployment: %w", err)
	}

	return nil
}

// LogEntry represents a single log event from CloudWatch.
type LogEntry struct {
	Timestamp time.Time
	Message   string
	Stream    string
}

// GetRecentLogs fetches the most recent log events from a CloudWatch log group.
func GetRecentLogs(ctx context.Context, region, logGroup string, limit int) ([]LogEntry, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("loading AWS config: %w", err)
	}

	client := cloudwatchlogs.NewFromConfig(cfg)

	// Get the most recent log streams
	streamsOutput, err := client.DescribeLogStreams(ctx, &cloudwatchlogs.DescribeLogStreamsInput{
		LogGroupName: aws.String(logGroup),
		OrderBy:      "LastEventTime",
		Descending:   aws.Bool(true),
		Limit:        aws.Int32(5),
	})
	if err != nil {
		return nil, fmt.Errorf("describing log streams: %w", err)
	}

	if len(streamsOutput.LogStreams) == 0 {
		return nil, nil
	}

	// Collect stream names
	var streamNames []string
	for _, s := range streamsOutput.LogStreams {
		streamNames = append(streamNames, aws.ToString(s.LogStreamName))
	}

	input := &cloudwatchlogs.FilterLogEventsInput{
		LogGroupName:   aws.String(logGroup),
		LogStreamNames: streamNames,
		Limit:          aws.Int32(int32(limit)),
	}

	output, err := client.FilterLogEvents(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("filtering log events: %w", err)
	}

	var entries []LogEntry
	for _, event := range output.Events {
		entries = append(entries, LogEntry{
			Timestamp: time.UnixMilli(aws.ToInt64(event.Timestamp)),
			Message:   aws.ToString(event.Message),
			Stream:    aws.ToString(event.LogStreamName),
		})
	}

	return entries, nil
}

// keepParams asks CloudFormation to keep the current value of every given
// stack parameter.
func keepParams(keys []string) []cftypes.Parameter {
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	params := make([]cftypes.Parameter, 0, len(sorted))
	for _, key := range sorted {
		params = append(params, cftypes.Parameter{ParameterKey: aws.String(key), UsePreviousValue: aws.Bool(true)})
	}
	return params
}

// isNoUpdatesError reports CloudFormation's answer to an update that would
// change nothing (the stack is already up to date).
func isNoUpdatesError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "No updates are to be performed")
}

// UpdateStackTemplate moves the stack to the template at templateURL,
// keeping every parameter the stack already has (parameters new in the
// template take their defaults). It returns false, nil when the stack is
// already on that template.
func UpdateStackTemplate(ctx context.Context, region, stackName, templateURL string) (bool, error) {
	client, err := newCFClient(ctx, region)
	if err != nil {
		return false, err
	}
	current, err := describeStack(ctx, client, stackName)
	if err != nil {
		return false, err
	}
	declared, err := templateParameters(ctx, client, templateURL)
	if err != nil {
		return false, err
	}
	// A parameter the new template no longer declares cannot be passed on.
	keys := make([]string, 0, len(current.Parameters))
	for k := range filterParams(current.Parameters, declared) {
		keys = append(keys, k)
	}
	_, err = client.UpdateStack(ctx, &cloudformation.UpdateStackInput{
		StackName:    aws.String(stackName),
		TemplateURL:  aws.String(templateURL),
		Parameters:   keepParams(keys),
		Capabilities: []cftypes.Capability{cftypes.CapabilityCapabilityNamedIam},
	})
	if isNoUpdatesError(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("updating stack: %w", err)
	}
	return true, nil
}

// updateOutcome classifies a stack status during an update: done reports a
// terminal status, err a failed or rolled-back update.
func updateOutcome(status, reason string) (done bool, err error) {
	switch status {
	case string(cftypes.StackStatusUpdateComplete):
		return true, nil
	case string(cftypes.StackStatusUpdateFailed),
		string(cftypes.StackStatusUpdateRollbackComplete),
		string(cftypes.StackStatusUpdateRollbackFailed):
		if reason == "" {
			reason = "check CloudFormation console for details"
		}
		return true, fmt.Errorf("stack update failed: %s - %s", status, reason)
	}
	return false, nil
}

// WaitForStackUpdate waits for a stack update to finish, reporting progress.
func WaitForStackUpdate(ctx context.Context, region, stackName string, progress func(status string)) (*StackOutput, error) {
	client, err := newCFClient(ctx, region)
	if err != nil {
		return nil, err
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			output, err := describeStack(ctx, client, stackName)
			if err != nil {
				return nil, err
			}
			if progress != nil {
				progress(output.Status)
			}
			if done, err := updateOutcome(output.Status, output.StatusReason); done {
				return output, err
			}
		}
	}
}
