package cluster

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

type fakeECS struct {
	clusters []ecstypes.Cluster
	services []ecstypes.Service
}

func (f *fakeECS) DescribeClusters(_ context.Context, _ *ecs.DescribeClustersInput, _ ...func(*ecs.Options)) (*ecs.DescribeClustersOutput, error) {
	return &ecs.DescribeClustersOutput{Clusters: f.clusters}, nil
}

// ListServices pages two ARNs at a time to exercise pagination.
func (f *fakeECS) ListServices(_ context.Context, in *ecs.ListServicesInput, _ ...func(*ecs.Options)) (*ecs.ListServicesOutput, error) {
	start := 0
	if in.NextToken != nil {
		for i, s := range f.services {
			if aws.ToString(s.ServiceArn) == *in.NextToken {
				start = i
			}
		}
	}
	out := &ecs.ListServicesOutput{}
	for i := start; i < len(f.services) && i < start+2; i++ {
		out.ServiceArns = append(out.ServiceArns, aws.ToString(f.services[i].ServiceArn))
	}
	if start+2 < len(f.services) {
		out.NextToken = f.services[start+2].ServiceArn
	}
	return out, nil
}

func (f *fakeECS) DescribeServices(_ context.Context, in *ecs.DescribeServicesInput, _ ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	out := &ecs.DescribeServicesOutput{}
	for _, arn := range in.Services {
		for _, s := range f.services {
			if aws.ToString(s.ServiceArn) == arn {
				out.Services = append(out.Services, s)
			}
		}
	}
	return out, nil
}

func svc(name string, public ecstypes.AssignPublicIp, sgs []string, subnets ...string) ecstypes.Service {
	s := ecstypes.Service{ServiceName: aws.String(name), ServiceArn: aws.String("arn:svc/" + name)}
	if len(subnets) > 0 {
		s.NetworkConfiguration = &ecstypes.NetworkConfiguration{AwsvpcConfiguration: &ecstypes.AwsVpcConfiguration{
			Subnets: subnets, SecurityGroups: sgs, AssignPublicIp: public,
		}}
	}
	return s
}

func TestDetectLaunchType(t *testing.T) {
	cases := []struct {
		name    string
		cluster ecstypes.Cluster
		want    string
	}{
		{"no instances, no providers", ecstypes.Cluster{}, LaunchTypeFargate},
		{"no instances, fargate providers", ecstypes.Cluster{CapacityProviders: []string{"FARGATE", "FARGATE_SPOT"}}, LaunchTypeFargate},
		{"instances registered", ecstypes.Cluster{RegisteredContainerInstancesCount: 2, CapacityProviders: []string{"FARGATE"}}, LaunchTypeEC2},
		{"asg provider scaled to zero", ecstypes.Cluster{CapacityProviders: []string{"FARGATE", "my-asg-provider"}}, LaunchTypeEC2},
	}
	for _, tc := range cases {
		got, err := detectLaunchType(context.Background(), &fakeECS{clusters: []ecstypes.Cluster{tc.cluster}}, "arn")
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	if _, err := detectLaunchType(context.Background(), &fakeECS{}, "arn"); err == nil {
		t.Error("missing cluster: expected an error")
	}
}

func TestDetectNetworking(t *testing.T) {
	api := &fakeECS{services: []ecstypes.Service{
		svc("zeta", ecstypes.AssignPublicIpDisabled, []string{"sg-2"}, "subnet-b", "subnet-a"),
		svc("ec2-host-mode", "", nil),
		svc("other", ecstypes.AssignPublicIpEnabled, []string{"sg-9"}, "subnet-z"),
		svc("alpha", ecstypes.AssignPublicIpDisabled, []string{"sg-1"}, "subnet-a", "subnet-b"),
	}}
	got, err := detectNetworking(context.Background(), api, "arn")
	if err != nil {
		t.Fatal(err)
	}
	want := &Networking{Subnets: []string{"subnet-a", "subnet-b"}, SecurityGroups: []string{"sg-1"}, AssignPublicIP: "DISABLED", Source: "service alpha"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	for name, empty := range map[string]*fakeECS{
		"no services":     {},
		"only non-awsvpc": {services: []ecstypes.Service{svc("ec2", "", nil)}},
	} {
		if got, err := detectNetworking(context.Background(), empty, "arn"); err != nil || got != nil {
			t.Errorf("%s: got %+v, %v; want nil, nil", name, got, err)
		}
	}
}

func TestResolveNetworking(t *testing.T) {
	detected := &Networking{Subnets: []string{"subnet-a"}, SecurityGroups: []string{"sg-1"}, AssignPublicIP: "DISABLED", Source: "service alpha"}

	got, err := resolveNetworking(detected, nil, nil, "")
	if err != nil || !reflect.DeepEqual(got, detected) {
		t.Errorf("detected only: got %+v, %v", got, err)
	}

	got, _ = resolveNetworking(detected, []string{"subnet-0f"}, nil, "")
	want := &Networking{Subnets: []string{"subnet-0f"}, AssignPublicIP: "ENABLED", Source: "flags"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("--subnets only: got %+v, want %+v", got, want)
	}

	got, _ = resolveNetworking(detected, nil, []string{"sg-7"}, "ENABLED")
	want = &Networking{Subnets: []string{"subnet-a"}, SecurityGroups: []string{"sg-7"}, AssignPublicIP: "ENABLED", Source: "service alpha"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("override sg and public ip: got %+v, want %+v", got, want)
	}

	if _, err := resolveNetworking(nil, nil, []string{"sg-7"}, ""); err == nil || !strings.Contains(err.Error(), "--subnets") {
		t.Errorf("nothing detected: got %v, want an error naming --subnets", err)
	}
	if _, err := resolveNetworking(nil, []string{"vpc-123"}, nil, ""); err == nil {
		t.Error("bad subnet id: expected an error")
	}
}
