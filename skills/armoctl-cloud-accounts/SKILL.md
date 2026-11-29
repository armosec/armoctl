---
name: armoctl-cloud-accounts
description: Cloud account onboarding — list/connect/disconnect ECS accounts. Use to see which AWS accounts ARMO is monitoring or to onboard a new one.
---

# armoctl-cloud-accounts

Cloud accounts is the AWS-side onboarding surface. Today it covers ECS account connection state; future cloud surfaces (EKS, GCP) will land here.

## Commands

- `ecs` — ECS cluster connections
- `ecs connect [cluster-arn]` — Print the CloudFormation install link of a registered ECS cluster (to connect a cluster, use 'armoctl ecs cluster connect')
- `ecs disconnect [cluster-arn]` — Remove an ECS cluster from ARMO (registration only; 'armoctl ecs cluster disconnect' also deletes the stack)
- `ecs list` — List ECS cluster connections
- `fields` — Print the ECS cluster resource cheatsheet

## Mutations

Any command that writes (create, update, delete, status changes, …) follows the safety contract of the `armoctl` skill:

1. Run it with `--dry-run` and show the user what will change.
2. Ask the user to confirm and wait for an explicit "yes". The original request is not confirmation.
3. After the user confirms, re-run the identical command with `--yes` in place of `--dry-run`. If any argument changes, dry-run and confirm again.

This holds even when the host auto-approves `armoctl` commands.

## Resource fields

### ecs

| Field | Description |
|---|---|
| `clusterARN` | AWS ECS cluster ARN. |
| `clusterName` | Cluster name. |
| `region` | AWS region. |
| `awsAccountID` | AWS account ID. |
| `operatorStatus` | Connection status reported for the ECS operator: PENDING, HEALTHY or DISCONNECTED. |
| `operatorVersion` | Version of the ECS operator running in the cluster. |
| `lastKeepAlive` | RFC3339 time of the operator's last keepalive. |

## Field semantics

**`operatorStatus`** — PENDING: registered, the ECS operator has not reported yet (the CloudFormation stack is missing or still starting). HEALTHY: the operator reports in. DISCONNECTED: no keepalive for 30 minutes. Connect a cluster with 'armoctl ecs cluster connect'.

## Recipes

### List ECS accounts

```
armoctl cloud-accounts ecs list
```

