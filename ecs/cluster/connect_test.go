package cluster

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

var testCluster = &ClusterInfo{ARN: testClusterARN, Region: "us-east-1", AccountID: "123456789012", ClusterName: "my-cluster"}

type connectRecorder struct {
	created       bool
	registerErr   error
	link          string
	createErr     error
	waitErr       error
	gotStack      *StackInput
	deregistered  int
	waited        int
	stackAfterErr bool
}

func (r *connectRecorder) deps() connectDeps {
	return connectDeps{
		register: func(context.Context, string) (string, bool, error) { return r.link, r.created, r.registerErr },
		deregister: func(context.Context, string) error {
			r.deregistered++
			return nil
		},
		createStack: func(_ context.Context, in StackInput) error {
			r.gotStack = &in
			return r.createErr
		},
		stackExists: func(context.Context, string, string) (bool, error) { return r.stackAfterErr, nil },
		waitStack: func(context.Context, string, string) (*StackOutput, error) {
			r.waited++
			return &StackOutput{Outputs: map[string]string{"EcsOperatorServiceArn": "arn:svc"}}, r.waitErr
		},
		logf: func(string, ...any) {},
	}
}

func fargatePlan() *connectPlan {
	return &connectPlan{
		Cluster:    testCluster,
		LaunchType: LaunchTypeFargate,
		Networking: &Networking{Subnets: []string{"subnet-0a", "subnet-0b"}, SecurityGroups: []string{"sg-01"}, AssignPublicIP: "DISABLED", Source: "service web"},
		Tags:       map[string]string{"Owner": "me"},
	}
}

func testLink() string {
	return backendStackLink("us-east-1", "https://bucket.s3.amazonaws.com/t.yaml", "armo-ecs-my-cluster",
		map[string]string{"ClusterName": "my-cluster", "AccessKey": "secret", "CustomerGUID": "guid"})
}

func TestParseStackLink_NeverLeaksTheLinkAndNeedsCredentials(t *testing.T) {
	bad := "https://x.console.aws.amazon.com/cloudformation/home#/stacks/quickcreate?param_AccessKey=TOPSECRET&templateUrl=%zz"
	_, err := parseStackLink(bad)
	if err == nil || strings.Contains(err.Error(), "TOPSECRET") {
		t.Errorf("err = %v; want an error that does not quote the link", err)
	}
	noKey := backendStackLink("us-east-1", "https://bucket/t.yaml", "s", map[string]string{"AccessKey": "", "CustomerGUID": "g"})
	if _, err := parseStackLink(noKey); err == nil || !strings.Contains(err.Error(), "AccessKey") {
		t.Errorf("empty access key: got %v, want an error naming AccessKey", err)
	}
}

func TestRunConnect_CreatesStackFromLinkPlusPlan(t *testing.T) {
	r := &connectRecorder{created: true, link: testLink()}
	result, err := runConnect(context.Background(), r.deps(), fargatePlan())
	if err != nil {
		t.Fatal(err)
	}
	want := &StackInput{
		Region:      "us-east-1",
		StackName:   "armo-ecs-my-cluster",
		TemplateURL: "https://bucket.s3.amazonaws.com/t.yaml",
		Params: map[string]string{
			"ClusterName": "my-cluster", "AccessKey": "secret", "CustomerGUID": "guid",
			"LaunchType": "FARGATE", "FargateSubnetIds": "subnet-0a,subnet-0b",
			"FargateSecurityGroupIds": "sg-01", "FargateAssignPublicIp": "DISABLED",
		},
		Tags: map[string]string{"Owner": "me"},
	}
	if !reflect.DeepEqual(r.gotStack, want) {
		t.Errorf("stack input:\n got %+v\nwant %+v", r.gotStack, want)
	}
	if r.deregistered != 0 || r.waited != 1 {
		t.Errorf("deregistered=%d waited=%d; want 0 and 1", r.deregistered, r.waited)
	}
	if result["stackName"] != "armo-ecs-my-cluster" || result["launchType"] != "FARGATE" {
		t.Errorf("result = %v", result)
	}
}

func TestRunConnect_EC2AddsOnlyLaunchType(t *testing.T) {
	r := &connectRecorder{link: testLink()}
	if _, err := runConnect(context.Background(), r.deps(), &connectPlan{Cluster: testCluster, LaunchType: LaunchTypeEC2}); err != nil {
		t.Fatal(err)
	}
	if got := r.gotStack.Params["LaunchType"]; got != "EC2" {
		t.Errorf("LaunchType = %q", got)
	}
	for k := range r.gotStack.Params {
		if strings.HasPrefix(k, "Fargate") {
			t.Errorf("unexpected parameter %s for EC2", k)
		}
	}
}

func TestRunConnect_FailureUndoesOnlyOwnRegistration(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name     string
		rec      connectRecorder
		wantUndo int
	}{
		{"register failed after creating", connectRecorder{created: true, registerErr: boom}, 1},
		{"register failed before creating", connectRecorder{registerErr: boom}, 0},
		{"unreadable link, created", connectRecorder{created: true, link: "https://nope"}, 1},
		{"create failed, created", connectRecorder{created: true, link: testLink(), createErr: boom}, 1},
		// CreateStack errored but the stack is there: the outcome is unknown, keep the registration.
		{"create errored but stack exists, created", connectRecorder{created: true, link: testLink(), createErr: boom, stackAfterErr: true}, 0},
		{"create failed, already registered", connectRecorder{link: testLink(), createErr: boom}, 0},
		{"stack rolled back, created", connectRecorder{created: true, link: testLink(), waitErr: &StackFailedError{Status: "ROLLBACK_COMPLETE"}}, 1},
		{"stack rolled back, already registered", connectRecorder{link: testLink(), waitErr: &StackFailedError{Status: "ROLLBACK_COMPLETE"}}, 0},
		// Outcome unknown: CloudFormation may still finish the stack, so the registration stays.
		{"interrupted while waiting, created", connectRecorder{created: true, link: testLink(), waitErr: context.Canceled}, 0},
		{"aws error while waiting, created", connectRecorder{created: true, link: testLink(), waitErr: boom}, 0},
	}
	for _, tc := range cases {
		r := tc.rec
		if _, err := runConnect(context.Background(), r.deps(), fargatePlan()); err == nil {
			t.Errorf("%s: expected an error", tc.name)
		}
		if r.deregistered != tc.wantUndo {
			t.Errorf("%s: deregistered %d times, want %d", tc.name, r.deregistered, tc.wantUndo)
		}
	}
}

func TestBuildConnectPlan(t *testing.T) {
	ctx := context.Background()
	fargate := &fakeECS{
		clusters: []ecstypes.Cluster{{}},
		services: []ecstypes.Service{svc("web", ecstypes.AssignPublicIpEnabled, []string{"sg-01"}, "subnet-0a")},
	}
	plan, err := buildConnectPlan(ctx, fargate, testCluster, "", nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.LaunchType != LaunchTypeFargate || plan.Networking == nil || plan.Networking.Source != "service web" {
		t.Errorf("detected plan = %+v, networking %+v", plan, plan.Networking)
	}

	// Fargate with nothing to copy from stops and asks for --subnets.
	if _, err := buildConnectPlan(ctx, &fakeECS{clusters: []ecstypes.Cluster{{}}}, testCluster, "", nil, nil, "", nil); err == nil || !strings.Contains(err.Error(), "--subnets") {
		t.Errorf("no services: got %v, want an error naming --subnets", err)
	}

	ec2 := &fakeECS{clusters: []ecstypes.Cluster{{RegisteredContainerInstancesCount: 1}}}
	plan, err = buildConnectPlan(ctx, ec2, testCluster, "", nil, nil, "", nil)
	if err != nil || plan.LaunchType != LaunchTypeEC2 || plan.Networking != nil {
		t.Errorf("ec2 plan = %+v, %v", plan, err)
	}
	if _, err := buildConnectPlan(ctx, ec2, testCluster, "", []string{"subnet-0a"}, nil, "", nil); err == nil {
		t.Error("Fargate flags on an EC2 cluster: expected an error")
	}
	// --launch-type overrides detection (lower case accepted).
	plan, err = buildConnectPlan(ctx, ec2, testCluster, "fargate", []string{"subnet-0a"}, nil, "", nil)
	if err != nil || plan.LaunchType != LaunchTypeFargate || plan.Networking.Source != "flags" {
		t.Errorf("forced fargate plan = %+v, %v", plan, err)
	}
	if _, err := buildConnectPlan(ctx, ec2, testCluster, "lambda", nil, nil, "", nil); err == nil {
		t.Error("bad launch type: expected an error")
	}
}

func TestConnectPreviewHasNoSecret(t *testing.T) {
	preview := fargatePlan().preview()
	stack := preview["createStack"].(map[string]any)
	params := stack["parameters"].(map[string]string)
	if _, ok := params["AccessKey"]; ok {
		t.Error("the dry-run preview must not carry the access key")
	}
	if params["FargateSubnetIds"] != "subnet-0a,subnet-0b" || stack["stackName"] != "armo-ecs-my-cluster" {
		t.Errorf("preview = %v", preview)
	}
}

func TestRunDisconnect(t *testing.T) {
	cases := []struct {
		name                     string
		stackExists, registered  bool
		wantDeleted, wantDeregis bool
	}{
		{"both present", true, true, true, true},
		{"stack already gone", false, true, false, true},
		{"not registered", true, false, true, false},
		{"nothing left", false, false, false, false},
	}
	for _, tc := range cases {
		var order []string
		d := disconnectDeps{
			stackExists: func(context.Context, string, string) (bool, error) { return tc.stackExists, nil },
			deleteStack: func(context.Context, string, string) error { order = append(order, "stack"); return nil },
			deregister: func(context.Context, string) (bool, error) {
				order = append(order, "deregister")
				return tc.registered, nil
			},
			logf: func(string, ...any) {},
		}
		res, err := runDisconnect(context.Background(), d, testCluster, "armo-ecs-my-cluster")
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if res["stackDeleted"] != tc.wantDeleted || res["deregistered"] != tc.wantDeregis {
			t.Errorf("%s: result %v", tc.name, res)
		}
		if order[len(order)-1] != "deregister" {
			t.Errorf("%s: the stack must be deleted before deregistering, got %v", tc.name, order)
		}
	}
}
