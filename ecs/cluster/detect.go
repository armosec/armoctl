package cluster

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

const (
	LaunchTypeEC2     = "EC2"
	LaunchTypeFargate = "FARGATE"

	assignPublicIPEnabled  = "ENABLED"
	assignPublicIPDisabled = "DISABLED"
)

// ecsAPI is the part of the ECS client that detection reads.
type ecsAPI interface {
	DescribeClusters(ctx context.Context, in *ecs.DescribeClustersInput, opts ...func(*ecs.Options)) (*ecs.DescribeClustersOutput, error)
	ListServices(ctx context.Context, in *ecs.ListServicesInput, opts ...func(*ecs.Options)) (*ecs.ListServicesOutput, error)
	DescribeServices(ctx context.Context, in *ecs.DescribeServicesInput, opts ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
}

func newECSClient(ctx context.Context, region string) (*ecs.Client, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("loading AWS config: %w", err)
	}
	return ecs.NewFromConfig(cfg), nil
}

// Networking is where the operator task runs on Fargate.
type Networking struct {
	Subnets        []string
	SecurityGroups []string
	AssignPublicIP string
	// Source says where the values came from: "flags" or "service <name>".
	Source string
}

// detectLaunchType returns FARGATE for a cluster that cannot run EC2 tasks:
// no container instances registered and no capacity provider other than
// FARGATE / FARGATE_SPOT. An Auto Scaling capacity provider scaled to zero
// still makes the cluster an EC2 one.
func detectLaunchType(ctx context.Context, api ecsAPI, clusterARN string) (string, error) {
	out, err := api.DescribeClusters(ctx, &ecs.DescribeClustersInput{Clusters: []string{clusterARN}})
	if err != nil {
		return "", fmt.Errorf("describing cluster: %w", err)
	}
	if len(out.Clusters) == 0 {
		return "", fmt.Errorf("cluster %s not found (check the ARN and your AWS credentials)", clusterARN)
	}
	c := out.Clusters[0]
	if c.RegisteredContainerInstancesCount > 0 {
		return LaunchTypeEC2, nil
	}
	for _, cp := range c.CapacityProviders {
		if cp != "FARGATE" && cp != "FARGATE_SPOT" {
			return LaunchTypeEC2, nil
		}
	}
	return LaunchTypeFargate, nil
}

// detectNetworking copies the awsvpc networking of a service already running
// in the cluster: the most common subnet set wins, ties go to the service
// that sorts first by name. It returns nil when no service has one.
func detectNetworking(ctx context.Context, api ecsAPI, clusterARN string) (*Networking, error) {
	var arns []string
	var token *string
	for {
		out, err := api.ListServices(ctx, &ecs.ListServicesInput{Cluster: aws.String(clusterARN), NextToken: token})
		if err != nil {
			return nil, fmt.Errorf("listing services: %w", err)
		}
		arns = append(arns, out.ServiceArns...)
		if out.NextToken == nil {
			break
		}
		token = out.NextToken
	}

	var services []ecstypes.Service
	for start := 0; start < len(arns); start += 10 {
		end := min(start+10, len(arns))
		out, err := api.DescribeServices(ctx, &ecs.DescribeServicesInput{Cluster: aws.String(clusterARN), Services: arns[start:end]})
		if err != nil {
			return nil, fmt.Errorf("describing services: %w", err)
		}
		services = append(services, out.Services...)
	}
	sort.Slice(services, func(i, j int) bool {
		return aws.ToString(services[i].ServiceName) < aws.ToString(services[j].ServiceName)
	})

	count := map[string]int{}
	first := map[string]*Networking{}
	for _, s := range services {
		if s.NetworkConfiguration == nil || s.NetworkConfiguration.AwsvpcConfiguration == nil {
			continue
		}
		vpc := s.NetworkConfiguration.AwsvpcConfiguration
		if len(vpc.Subnets) == 0 {
			continue
		}
		subnets := append([]string(nil), vpc.Subnets...)
		sort.Strings(subnets)
		key := strings.Join(subnets, ",")
		count[key]++
		if first[key] == nil {
			public := assignPublicIPDisabled
			if vpc.AssignPublicIp == ecstypes.AssignPublicIpEnabled {
				public = assignPublicIPEnabled
			}
			first[key] = &Networking{
				Subnets:        subnets,
				SecurityGroups: append([]string(nil), vpc.SecurityGroups...),
				AssignPublicIP: public,
				Source:         "service " + aws.ToString(s.ServiceName),
			}
		}
	}

	var best *Networking
	bestCount := 0
	for key, n := range count {
		cand := first[key]
		if n > bestCount || (n == bestCount && cand.Source < best.Source) {
			best, bestCount = cand, n
		}
	}
	return best, nil
}

var (
	subnetIDRe = regexp.MustCompile(`^subnet-[0-9a-f]+$`)
	sgIDRe     = regexp.MustCompile(`^sg-[0-9a-f]+$`)
)

// resolveNetworking combines the flags with what was detected. --subnets
// replaces detection altogether (security groups then default to the VPC's
// default group and the public IP to ENABLED); without it, the other two
// flags override single values of the detected networking.
func resolveNetworking(detected *Networking, subnets, securityGroups []string, assignPublicIP string) (*Networking, error) {
	for _, s := range subnets {
		if !subnetIDRe.MatchString(s) {
			return nil, fmt.Errorf("invalid subnet ID %q in --subnets", s)
		}
	}
	for _, s := range securityGroups {
		if !sgIDRe.MatchString(s) {
			return nil, fmt.Errorf("invalid security group ID %q in --security-groups", s)
		}
	}
	switch assignPublicIP {
	case "", assignPublicIPEnabled, assignPublicIPDisabled:
	default:
		return nil, fmt.Errorf("--assign-public-ip must be ENABLED or DISABLED, got %q", assignPublicIP)
	}

	var n Networking
	switch {
	case len(subnets) > 0:
		n = Networking{Subnets: subnets, AssignPublicIP: assignPublicIPEnabled, Source: "flags"}
	case detected != nil:
		n = *detected
	default:
		return nil, fmt.Errorf("could not detect Fargate networking for this cluster (no service with awsvpc networking to copy from); pass --subnets")
	}
	if len(securityGroups) > 0 {
		n.SecurityGroups = securityGroups
	}
	if assignPublicIP != "" {
		n.AssignPublicIP = assignPublicIP
	}
	return &n, nil
}
