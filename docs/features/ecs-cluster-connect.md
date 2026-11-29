---
type: feature
status: active
owner: armosec
scope: repo
related_code:
  - ecs/cluster/cluster.go
  - ecs/cluster/connect.go
  - ecs/cluster/disconnect.go
  - ecs/cluster/status.go
  - ecs/cluster/upgrade.go
  - ecs/cluster/register.go
  - ecs/cluster/stacklink.go
  - ecs/cluster/detect.go
  - ecs/cluster/cloudformation.go
  - cmd/cloudaccounts/ecs_disconnect.go
---

# Connecting an ECS cluster (`armoctl ecs cluster`)

`armoctl ecs cluster connect -c <cluster-arn>` connects an ECS cluster to ARMO
the same way the ARMO UI does: same backend calls, same CloudFormation
template. armoctl has no template of its own.

Connecting a cluster is independent from patching task definitions
(`ecs patch`, `ecs instrument`). Connecting puts the cluster on the Accounts
page and deploys the ECS operator (inventory and keepalive); patching adds the
runtime-detection sidecar to Fargate tasks.

| Launch type | What the stack deploys |
|---|---|
| EC2 | ECS operator and node agent (daemon) |
| FARGATE | ECS operator only, as a Fargate task |

## Commands

| Command | What it does |
|---|---|
| `ecs cluster connect -c <arn>` | Registers the cluster and creates the stack |
| `ecs cluster status -c <arn>` | ARMO's view (operator status, last keepalive) and the stack's status |
| `ecs cluster upgrade -c <arn>` | Moves the stack to ARMO's current template, keeping its parameters |
| `ecs cluster disconnect -c <arn>` | Deletes the stack, then removes the cluster from ARMO |

`ecs operator install | uninstall | status | upgrade` are hidden, deprecated
aliases of the same commands. They use the new stack name too: for a stack
created by an older armoctl (`armo-operator-<cluster>`), pass
`--stack-name armo-operator-<cluster>` to `uninstall` and `status`.

`connect`, `upgrade` and `disconnect` honour the global `--dry-run` (print what
would happen, change nothing) and `--yes` (skip the confirmation prompt, needed
when stdin is not a terminal).

## connect, step by step

1. **Plan (read-only).** The launch type is `--launch-type`, or detected:
   `FARGATE` when the cluster has no registered container instances and no
   capacity provider other than `FARGATE` / `FARGATE_SPOT`, otherwise `EC2`.
   For Fargate the operator task needs networking:
   - `--subnets` given: the flags are used as they are. Security groups default
     to the VPC's default group, the public IP to `ENABLED`.
   - otherwise the networking is copied from a service in the cluster that uses
     `awsvpc` networking (the most common subnet set; ties go to the service
     that sorts first by name). `--security-groups` and `--assign-public-ip`
     override single values.
   - nothing to copy from: the command stops and asks for `--subnets`.

   If the stack `armo-ecs-<cluster>` already exists, the command stops here
   and points to `status`, `upgrade` and `disconnect`. Otherwise the plan is
   printed and confirmed before anything is changed. `--dry-run` stops here.
2. **Register.** `GET /api/v1/accounts/ecs?clusterARN=` returns the stack link
   if the cluster is already registered. If it answers "not found",
   `POST /api/v1/accounts/ecs {"clusterARN": ...}` registers it, and the GET
   is retried every 3 s for up to 60 s until it returns the link.
   The GET also grants the cluster's AWS account pull access to ARMO's images.
3. **Read the stack link.** The backend returns a CloudFormation console
   quick-create link. armoctl takes `templateUrl`, `stackName`
   (`armo-ecs-<cluster>`) and every `param_*` from it, and adds `LaunchType`
   and, for Fargate, `FargateSubnetIds`, `FargateSecurityGroupIds`,
   `FargateAssignPublicIp`. The link carries parameters the template does not
   declare (the console ignores them, the API rejects them), so armoctl reads
   the template's parameters (`GetTemplateSummary`) and passes only those. A
   link it cannot read, or one without credentials, is an error.
4. **Create the stack** with `CAPABILITY_NAMED_IAM`, the `--tags` plus
   `armo.io/managed-by=armoctl` as stack tags (CloudFormation propagates them
   to the resources), and wait for it.
5. **On failure**, if this run registered the cluster and no stack came of it
   (the link was unusable, `CreateStack` was rejected and left no stack, or
   the stack reached a failed status), the registration is removed again, so no never-connected
   cluster is left on the Accounts page. A cluster that was already registered
   is left alone. If the wait is interrupted or AWS becomes unreachable, the
   outcome is unknown and the registration stays; `ecs cluster status` shows
   how the stack ended. A failed stack stays for `status` to explain;
   `ecs cluster disconnect` removes it.

The operator needs outbound internet access to reach ARMO and ECR: a public IP
in a public subnet, or a NAT gateway.

## disconnect

The stack is deleted first (while the operator runs, its keepalive would
register the cluster again). ARMO then removes the registration
asynchronously and answers the `DELETE` the same way whether or not the
cluster was registered, so armoctl looks the cluster up in
`POST /api/v1/accounts/ecs/list` first, and after the `DELETE` waits (up to
60 s) until it is no longer listed. Either half is skipped when already gone.

## Things to know

- An EC2 cluster with no container instances and no capacity provider looks
  like a Fargate one. Pass `--launch-type EC2` for it.

- The image versions are pinned in the template, so `upgrade` is how the
  operator and node agent are upgraded.
- The launch type of an existing stack cannot be changed. Disconnect and
  connect again.
- The access key reaches CloudFormation as a stack parameter, as in the UI
  flow. armoctl never prints it; the dry-run output has no credentials.
- ARMO removes clusters whose operator never reports in, so a registration
  without a running stack does not stay on the Accounts page.

## `cloud-accounts ecs`

`armoctl cloud-accounts ecs list | connect | disconnect` are thin API calls:
`list` shows ARMO's registered clusters, `connect <arn>` prints the stack link
of a registered cluster, `disconnect <arn>` removes the registration only
(`DELETE /api/v1/accounts/ecs` with the ARN in the JSON body).
