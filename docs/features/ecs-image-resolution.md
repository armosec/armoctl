---
type: feature
status: active
owner: armosec
scope: repo
related_code:
  - internal/sensors/sensors.go
  - ecs/ecs.go
  - ecs/aws.go
  - ecs/cluster/register.go
---

# ECS sidecar image resolution

armoctl does not hardcode ARMO's ECR account, region or image tags. The ARMO
API is the source of truth for both, because the ECR account differs per
environment (prod and stage use different AWS accounts).

## Where images come from

`GET /api/v1/sensors/version?region=<region>` returns the pinned versions and,
for that region, the tagless ECR repositories:

```json
{"ptraceAgent":"v0.0.613","ecsOperator":"v0.0.32",
 "images":{"ptraceAgent":"<acct>.dkr.ecr.<region>.amazonaws.com/ecs-ptrace-agent",
           "ecsOperator":"<acct>.dkr.ecr.<region>.amazonaws.com/ecs-operator"}}
```

armoctl builds `repository:version` (`internal/sensors`).

| Command | Region used | Override |
|---|---|---|
| `ecs patch <task-def ARN>`, `ecs instrument -c <cluster ARN>` | the ARN's region | `--agent-image` |
| `ecs patch <file or ->`, `ecs instrument -c <cluster name>` | the AWS config region (`AWS_REGION` or profile) | `--agent-image` |

An explicit `--agent-image` skips the image lookup and makes no backend call at
all (offline preview works). If the lookup
fails, or the API returns no image for the region, the command stops with an
error naming the flag. There is no fallback to a guessed image.

## Operator and node agent images

The ECS operator and the EC2 node agent are not resolved by armoctl. They are
deployed by `armoctl ecs cluster connect` from ARMO's CloudFormation template,
which pins their versions. See [ecs-cluster-connect.md](ecs-cluster-connect.md).

## Pull access

The images are private. Connecting the cluster (`armoctl ecs cluster connect`,
or the ARMO UI) adds the cluster's AWS account to the pull policy of ARMO's ECS
repositories in that region (operator, EC2 agent, ptrace sidecar). Connect the
cluster before `ecs patch`: until then, Fargate tasks cannot pull the sidecar
image.
