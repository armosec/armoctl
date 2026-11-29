package cloudaccounts

import "github.com/armosec/armoctl/internal/skillmeta"

func init() {
	skillmeta.Register(skillmeta.Meta{
		Name:    "armoctl-cloud-accounts",
		Cluster: "cloud-accounts",
		Description: "Cloud account onboarding — list/connect/disconnect ECS accounts. Use to see which " +
			"AWS accounts ARMO is monitoring or to onboard a new one.",
		Summary: "Cloud accounts is the AWS-side onboarding surface. Today it covers ECS account " +
			"connection state; future cloud surfaces (EKS, GCP) will land here.",
		FieldNotes: map[string]string{
			"operatorStatus": "PENDING: registered, the ECS operator has not reported yet (the CloudFormation " +
				"stack is missing or still starting). HEALTHY: the operator reports in. DISCONNECTED: no " +
				"keepalive for 30 minutes. Connect a cluster with 'armoctl ecs cluster connect'.",
		},
		Cheatsheet: convertCheatsheet(Cheatsheet()),
		Recipes: []skillmeta.Recipe{
			{
				Title: "List ECS accounts",
				Body:  "```\narmoctl cloud-accounts ecs list\n```",
			},
		},
	})
}

func convertCheatsheet(in []Field) map[string][]skillmeta.Field {
	fs := make([]skillmeta.Field, len(in))
	for i, f := range in {
		fs[i] = skillmeta.Field{Name: f.Name, Doc: f.Doc}
	}
	return map[string][]skillmeta.Field{"ecs": fs}
}
