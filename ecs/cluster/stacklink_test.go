package cluster

import (
	"net/url"
	"reflect"
	"testing"
)

// backendStackLink mirrors backend cloudposturemanager.GenerateStackLink.
func backendStackLink(region, templateURL, stackName string, params map[string]string) string {
	fragment := url.Values{}
	if templateURL != "" {
		fragment.Set("templateUrl", templateURL)
	}
	if stackName != "" {
		fragment.Set("stackName", stackName)
	}
	for k, v := range params {
		fragment.Set("param_"+k, v)
	}
	return "https://" + region + ".console.aws.amazon.com/cloudformation/home?region=" + region +
		"#/stacks/quickcreate?" + fragment.Encode()
}

func TestParseStackLink(t *testing.T) {
	const tmpl = "https://armo-cadr-prod.s3.us-east-1.amazonaws.com/armo-ecs-agent-stack.yaml"
	link := backendStackLink("eu-west-1", tmpl, "armo-ecs-c1", map[string]string{
		"ClusterName": "c1", "AccessKey": "k+/=", "ApiUrl": "https://api.armosec.io", "CustomerGUID": "g",
	})
	got, err := parseStackLink(link)
	if err != nil {
		t.Fatalf("parseStackLink: %v", err)
	}
	want := &StackLink{
		TemplateURL: tmpl,
		StackName:   "armo-ecs-c1",
		Params:      map[string]string{"ClusterName": "c1", "AccessKey": "k+/=", "ApiUrl": "https://api.armosec.io", "CustomerGUID": "g"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestParseStackLinkErrors(t *testing.T) {
	cases := map[string]string{
		"empty":           "",
		"no fragment":     "https://eu-west-1.console.aws.amazon.com/cloudformation/home?region=eu-west-1",
		"not quickcreate": "https://x.console.aws.amazon.com/cloudformation/home?region=x#/stacks/create?templateUrl=https://t&stackName=s",
		"no templateUrl":  backendStackLink("eu-west-1", "", "s", nil),
		"no stackName":    backendStackLink("eu-west-1", "https://t", "", nil),
		"http template":   backendStackLink("eu-west-1", "http://t/x.yaml", "s", nil),
	}
	for name, link := range cases {
		if _, err := parseStackLink(link); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
