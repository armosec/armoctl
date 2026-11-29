# ECS cluster connect Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `armoctl ecs cluster connect -c <arn>` onboards an ECS cluster (EC2 or Fargate) with the same backend calls and the same CloudFormation template as the UI.

**Architecture:** The package `ecs/operator` becomes `ecs/cluster`. `connect` registers the cluster, reads the backend's quick-create stack link, parses template URL, stack name and parameters out of it, adds launch type and Fargate networking (flags or detected from the cluster), and creates the stack. The embedded template is deleted. `disconnect`, `status` and `upgrade` work on the same stack; the old `ecs operator` names are hidden aliases.

**Tech Stack:** Go, cobra, aws-sdk-go-v2 (cloudformation, ecs), existing `internal/apiclient`, `internal/safety`, `cmd/cliflags`.

**Spec:** `shared-designs-and-docs/projects/2026-11-29-ecs-cluster-connect-cli/spec.md` (ticket SUB-10319)

## Global Constraints

- One template only: the `templateUrl` from `GET /accounts/ecs?clusterARN=`. No embedded template.
- `--dry-run` performs no backend write and no AWS write (AWS reads for detection are allowed).
- The access key never appears in output; any parameter named `AccessKey` is printed as `***`.
- A failed connect removes the registration only if this run created it.
- Stack name comes from the stack link (`armo-ecs-<cluster>`); for disconnect/status/upgrade the default is `armo-ecs-<cluster>`.
- Docs gate: `docs/features/ecs-cluster-connect.md` and updates to `docs/features/ecs-image-resolution.md` and `README.md` land in the same commit as the code.
- No AI attribution or Co-Authored-By lines in commits.

## Review Focus

- Stack link without `templateUrl`, without `stackName`, or not a quick-create link: connect fails with a clear error before any AWS write (Task 1 tests).
- Cluster with EC2 capacity providers but zero running instances (scaled to zero): must be detected as EC2, not Fargate (Task 2 tests).
- Fargate cluster with no services, or only non-awsvpc services: connect stops and asks for `--subnets` (Task 2/4 tests).
- `--security-groups` or `--assign-public-ip` given without `--subnets`: the flag overrides only that value of the detected networking (Task 2 tests).
- Disconnect when the stack is already gone or the cluster is not registered: each half is skipped, the other still runs, exit 0 (Task 5 tests).

---

### Task 1: Package rename and stack-link parsing

**Files:**
- Move: `ecs/operator/` → `ecs/cluster/` (package `cluster`); update `ecs/ecs.go` import
- Create: `ecs/cluster/stacklink.go`, `ecs/cluster/stacklink_test.go`

**Interfaces:**
- Produces: `type StackLink struct { TemplateURL, StackName string; Params map[string]string }`, `func parseStackLink(link string) (*StackLink, error)`

- [ ] Test `TestParseStackLink`: input built exactly like backend `GenerateStackLink` (`https://eu-west-1.console.aws.amazon.com/cloudformation/home?region=eu-west-1#/stacks/quickcreate?templateUrl=...&stackName=armo-ecs-c1&param_ClusterName=c1&param_AccessKey=k`) yields TemplateURL, StackName `armo-ecs-c1`, Params `{ClusterName:c1, AccessKey:k}`. Error cases: no fragment, fragment path not `/stacks/quickcreate`, missing templateUrl, missing stackName.
- [ ] Implement, run `go test ./ecs/...`, commit.

### Task 2: Launch type and networking detection

**Files:**
- Create: `ecs/cluster/detect.go`, `ecs/cluster/detect_test.go`

**Interfaces:**
- Produces:
  - `type ecsAPI interface { DescribeClusters; ListServices; DescribeServices }` (aws-sdk signatures)
  - `type Networking struct { Subnets, SecurityGroups []string; AssignPublicIP string; Source string }`
  - `func detectLaunchType(ctx, api ecsAPI, clusterARN string) (string, error)`: `FARGATE` when `registeredContainerInstancesCount == 0` and every capacity provider is `FARGATE`/`FARGATE_SPOT` (or none); else `EC2`. Cluster not found → error.
  - `func detectNetworking(ctx, api ecsAPI, clusterARN string) (*Networking, error)`: pages ListServices, DescribeServices in batches of 10, considers services with an awsvpc configuration, picks the most common sorted subnet set (ties: first service name alphabetically); `Source` is that service's name; nil when none.
  - `func resolveNetworking(detected *Networking, subnets, sgs []string, assignPublicIP string) (*Networking, error)`: `--subnets` given → use flags only (`Source: "flags"`, public IP default `ENABLED`); otherwise detected with any given flag overriding its value; nothing detected and no subnets → error `could not detect Fargate networking for this cluster; pass --subnets`.

- [ ] Tests with a fake `ecsAPI` for each Review Focus line that names this task plus the happy paths. Implement, test, commit.

### Task 3: CloudFormation layer on TemplateURL

**Files:**
- Modify: `ecs/cluster/cloudformation.go`; delete `ecs/cluster/template.go`, `ecs/cluster/template.yaml`
- Test: `ecs/cluster/cloudformation_test.go`

**Interfaces:**
- Produces:
  - `type StackInput struct { Region, StackName, TemplateURL string; Params, Tags map[string]string }`
  - `func buildCreateStackInput(in StackInput) *cloudformation.CreateStackInput` (pure; sorted params; tags = user tags plus `armo.io/managed-by=armoctl`; `CAPABILITY_NAMED_IAM`)
  - `func CreateStack(ctx, in StackInput) error` (existing "already exists" check; message points to `armoctl ecs cluster disconnect`)
  - `func UpdateStackTemplate(ctx, region, stackName, templateURL string) (changed bool, err error)`: every existing stack parameter `UsePreviousValue`, new `TemplateURL`.
  - `StackOutput` gains `Outputs map[string]string` and `Parameters map[string]string`; the two named ARN fields are removed.
- Remove: `StackParams`, `UpdateOperatorImage`, `upgradeStackParams`, `operatorImageFor`, `fetchSensors`.

- [ ] Tests for `buildCreateStackInput` and the previous-value parameter builder. Implement, `go build ./... && go test ./ecs/...`, commit.

### Task 4: `ecs cluster connect`

**Files:**
- Create: `ecs/cluster/cluster.go` (replaces `operator.go`), `ecs/cluster/connect.go` (replaces `install.go`), `ecs/cluster/connect_test.go`
- Modify: `ecs/cluster/register.go`, `ecs/cluster/register_test.go`, `ecs/ecs.go`

**Interfaces:**
- `ClusterCmd` (`Use: "cluster"`) and `OperatorCmd` (`Use: "operator"`, `Hidden`, `Deprecated: "use 'armoctl ecs cluster'"`), each built from constructor funcs `newConnectCmd(use string)`, etc. Aliases: install→connect, uninstall→disconnect, status, upgrade.
- `func registerCluster(ctx, c, arn, timeout, interval) (link string, created bool, err error)`: GET first; success → `created=false`. NotFound → POST then poll GET as today → `created=true`.
- `func deregisterCluster(ctx, c *apiclient.Client, arn string) error`: `DELETE /accounts/ecs` with JSON body `{"clusterARN": arn}`; NotFound is not an error.
- `type connectPlan struct { ClusterARN, LaunchType string; Networking *Networking; Tags map[string]string }`, `func (p connectPlan) stackParams() map[string]string` returning `LaunchType`, and for FARGATE `FargateSubnetIds` (comma-joined), `FargateSecurityGroupIds`, `FargateAssignPublicIp`.
- `func runConnect(ctx, deps connectDeps, plan connectPlan) (map[string]any, error)` with `connectDeps{ register, deregister, createStack, waitStack }` funcs so the flow is unit-testable.

Flags: `-c/--cluster` (required), `--launch-type` (`EC2|FARGATE`, default detect), `--subnets`, `--security-groups` (string slices), `--assign-public-ip` (`ENABLED|DISABLED`), `--tags` (`key=value,...`). Global `--dry-run`, `--yes` through `safety.Wrap` (`Command: "ecs.cluster.connect"`); the plan is printed to stderr before the prompt and is the dry-run `Preview`.

- [ ] Tests: `runConnect` happy path merges link params with plan params; stack create error with `created=true` calls deregister, with `created=false` does not; wait failure same; `registerCluster` GET-first cases; dry-run prints preview and calls no dep.
- [ ] Implement, test, commit.

### Task 5: disconnect, status, upgrade

**Files:**
- Create/replace: `ecs/cluster/disconnect.go` (from `uninstall.go`), `ecs/cluster/status.go`, `ecs/cluster/upgrade.go`, tests alongside

**Behaviour:**
- disconnect: `safety.Wrap` (`ecs.cluster.disconnect`); delete stack if it exists and wait; then `deregisterCluster`. Result reports `stackDeleted` and `deregistered`.
- status: stack status, parameters `LaunchType`, all outputs; plus the cluster's entry from `POST /accounts/ecs/list` matched by `clusterARN` (`operatorStatus`, `lastKeepAlive`), or "not registered".
- upgrade: GET stack link, `UpdateStackTemplate` with its `templateUrl`, wait.

- [ ] Tests for the disconnect Review Focus line (fake deps) and upgrade parameter keeping. Implement, test, commit.

### Task 6: cloud-accounts fixes and docs

**Files:**
- Modify: `cmd/cloudaccounts/ecs_disconnect.go` (+test), `cmd/cloudaccounts/types.go` (+tests), `cmd/cloudaccounts/ecs_connect.go`, `cmd/cloudaccounts/skill.go` if it names the columns, `root.go` help text, `README.md`
- Create: `docs/features/ecs-cluster-connect.md`; modify `docs/features/ecs-image-resolution.md`

- [ ] disconnect sends `{"clusterARN": arn}` as JSON body, no query; test asserts the request body.
- [ ] `ECSSummary` = `clusterARN, clusterName, awsAccountID, region, operatorStatus, lastKeepAlive` (verify names against a live `ecs list --full` response before fixing).
- [ ] connect help: "Print the CloudFormation install link (use `armoctl ecs cluster connect` to install)".
- [ ] Docs, `make armoctl`, `go test ./... && go test -race ./ecs/...`, `golangci-lint` if configured, commit.

### Task 7: Verify in armodev, then PRs

- [ ] Fargate-only cluster (tags `Owner`, `ExpirationDate`): `connect --dry-run` creates nothing; `connect -c <arn> --tags ... --yes` ends with the cluster `HEALTHY`; `status`; `upgrade` (no-op); `disconnect` removes stack and Accounts entry. Tear everything down.
- [ ] private-node-agent PR: `OperatorTag` v0.0.26 → v0.0.32 in `cmd/ecs/cloudformation.yaml` (verify the tag exists in ECR `057134155174` first).
- [ ] armoctl PR, hub docs PR (base `v2.0`).
