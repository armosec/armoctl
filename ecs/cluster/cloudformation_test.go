package cluster

import (
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

func TestBuildCreateStackInput(t *testing.T) {
	in := buildCreateStackInput(StackInput{
		Region: "us-east-1", StackName: "armo-ecs-c1", TemplateURL: "https://bucket/t.yaml",
		Params: map[string]string{"LaunchType": "FARGATE", "ClusterName": "c1"},
		Tags:   map[string]string{"Owner": "me", managedByTagKey: "someone-else"},
	})
	if aws.ToString(in.StackName) != "armo-ecs-c1" || aws.ToString(in.TemplateURL) != "https://bucket/t.yaml" || in.TemplateBody != nil {
		t.Errorf("stack name / template: %+v", in)
	}
	if len(in.Capabilities) != 1 || in.Capabilities[0] != cftypes.CapabilityCapabilityNamedIam {
		t.Errorf("capabilities = %v", in.Capabilities)
	}
	if len(in.Parameters) != 2 || aws.ToString(in.Parameters[0].ParameterKey) != "ClusterName" || aws.ToString(in.Parameters[1].ParameterValue) != "FARGATE" {
		t.Errorf("parameters = %+v", in.Parameters)
	}
	tags := map[string]string{}
	for _, tag := range in.Tags {
		tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	if tags["Owner"] != "me" || tags[managedByTagKey] != "armoctl" || len(tags) != 2 {
		t.Errorf("tags = %v", tags)
	}
}

func TestFilterParams(t *testing.T) {
	got := filterParams(
		map[string]string{"ClusterName": "c1", "EcsOperatorImage": "repo", "LaunchType": "FARGATE"},
		map[string]bool{"ClusterName": true, "LaunchType": true, "Region": true},
	)
	if len(got) != 2 || got["ClusterName"] != "c1" || got["LaunchType"] != "FARGATE" {
		t.Errorf("got %v; want only the declared parameters", got)
	}
}

func TestKeepParams(t *testing.T) {
	params := keepParams([]string{"LaunchType", "AccessKey"})
	if len(params) != 2 || aws.ToString(params[0].ParameterKey) != "AccessKey" {
		t.Fatalf("params = %+v", params)
	}
	for _, p := range params {
		if !aws.ToBool(p.UsePreviousValue) || p.ParameterValue != nil {
			t.Errorf("%s must keep its previous value", aws.ToString(p.ParameterKey))
		}
	}
}

func TestIsNoUpdatesError(t *testing.T) {
	if !isNoUpdatesError(errors.New("operation error CloudFormation: UpdateStack, api error ValidationError: No updates are to be performed.")) {
		t.Error("want true for the CloudFormation no-op error")
	}
	if isNoUpdatesError(errors.New("ValidationError: Stack does not exist")) || isNoUpdatesError(nil) {
		t.Error("want false for other errors and nil")
	}
}

func TestUpdateOutcome(t *testing.T) {
	cases := []struct {
		status        string
		done, wantErr bool
	}{
		{"UPDATE_IN_PROGRESS", false, false},
		{"UPDATE_COMPLETE_CLEANUP_IN_PROGRESS", false, false},
		{"UPDATE_COMPLETE", true, false},
		{"UPDATE_ROLLBACK_IN_PROGRESS", false, false},
		{"UPDATE_ROLLBACK_COMPLETE", true, true},
		{"UPDATE_ROLLBACK_FAILED", true, true},
		{"UPDATE_FAILED", true, true},
	}
	for _, c := range cases {
		done, err := updateOutcome(c.status, "reason")
		if done != c.done || (err != nil) != c.wantErr {
			t.Errorf("updateOutcome(%s) = %v, %v; want done=%v err=%v", c.status, done, err, c.done, c.wantErr)
		}
	}
}
