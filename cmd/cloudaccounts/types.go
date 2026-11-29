package cloudaccounts

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/armosec/armoctl/internal/clierr"
)

// codeForStatus returns the appropriate clierr.Code for an HTTP status code.
func codeForStatus(s int) clierr.Code {
	switch {
	case s == 401, s == 403:
		return clierr.CodeAuth
	case s == 404:
		return clierr.CodeNotFound
	case s == 409:
		return clierr.CodeConflict
	case s >= 400 && s < 500:
		return clierr.CodeBadInput
	default:
		return clierr.CodeServer
	}
}

// extractAPIMessage mirrors apiclient.mapHTTPError's body extraction so cloud-account
// commands that bypass apiclient.decode still surface the same human-readable error
// text as the rest of the CLI.
func extractAPIMessage(body []byte, status int) string {
	var msg struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &msg)
	if m := msg.Message; m != "" {
		return m
	}
	if m := msg.Error; m != "" {
		return m
	}
	if m := strings.TrimSpace(string(body)); m != "" {
		return m
	}
	return http.StatusText(status)
}

// ECSSummary lists the default columns; the names are the backend's JSON fields.
var ECSSummary = []string{"clusterARN", "clusterName", "region", "awsAccountID", "operatorStatus", "lastKeepAlive"}

type Field struct {
	Name string
	Doc  string
}

func Cheatsheet() []Field {
	return []Field{
		{"clusterARN", "AWS ECS cluster ARN."},
		{"clusterName", "Cluster name."},
		{"region", "AWS region."},
		{"awsAccountID", "AWS account ID."},
		{"operatorStatus", "Connection status reported for the ECS operator: PENDING, HEALTHY or DISCONNECTED."},
		{"operatorVersion", "Version of the ECS operator running in the cluster."},
		{"lastKeepAlive", "RFC3339 time of the operator's last keepalive."},
	}
}
