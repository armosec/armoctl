package cluster

import (
	"fmt"
	"net/url"
	"strings"
)

// StackLink is the CloudFormation quick-create link ARMO returns for a
// cluster, taken apart: the template, the stack name and the stack parameters
// the ARMO UI would launch the stack with.
type StackLink struct {
	TemplateURL string
	StackName   string
	Params      map[string]string
}

const quickCreatePath = "/stacks/quickcreate"

// parseStackLink reads a console quick-create link of the form
//
//	https://<region>.console.aws.amazon.com/cloudformation/home?region=<region>#/stacks/quickcreate?templateUrl=..&stackName=..&param_<Key>=<Value>
//
// armoctl creates the stack from the same template and parameters as the UI,
// so a link it cannot read is an error rather than something to guess around.
func parseStackLink(link string) (*StackLink, error) {
	// Errors must not quote the link or wrap url errors: both carry the
	// access key.
	u, err := url.Parse(link)
	if err != nil {
		return nil, fmt.Errorf("unreadable stack link from ARMO")
	}
	path, rawQuery, _ := strings.Cut(u.EscapedFragment(), "?")
	if path != quickCreatePath {
		return nil, fmt.Errorf("unexpected stack link from ARMO (not a CloudFormation quick-create link); upgrade armoctl")
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, fmt.Errorf("unreadable stack link from ARMO")
	}

	out := &StackLink{
		TemplateURL: values.Get("templateUrl"),
		StackName:   values.Get("stackName"),
		Params:      map[string]string{},
	}
	if !strings.HasPrefix(out.TemplateURL, "https://") {
		return nil, fmt.Errorf("stack link from ARMO has no https template URL")
	}
	if out.StackName == "" {
		return nil, fmt.Errorf("stack link from ARMO has no stack name")
	}
	for key, vals := range values {
		if name, ok := strings.CutPrefix(key, "param_"); ok && name != "" && len(vals) > 0 {
			out.Params[name] = vals[0]
		}
	}
	for _, required := range []string{"AccessKey", "CustomerGUID"} {
		if out.Params[required] == "" {
			return nil, fmt.Errorf("stack link from ARMO has no %s; check that your account has an agent access key", required)
		}
	}
	return out, nil
}
