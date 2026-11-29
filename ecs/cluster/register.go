package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/armosec/armoctl/internal/apiclient"
	"github.com/armosec/armoctl/internal/clierr"
)

const (
	registerTimeout  = 60 * time.Second
	registerInterval = 3 * time.Second

	accountsECSPath = "/accounts/ecs"
)

type stackLinkResponse struct {
	StackLink string `json:"stackLink"`
}

// getStackLink asks ARMO for the cluster's CloudFormation stack link. The
// call also grants the cluster's AWS account pull access to ARMO's images.
// It answers "not found" for a cluster that is not registered.
func getStackLink(ctx context.Context, c *apiclient.Client, clusterARN string) (string, error) {
	var resp stackLinkResponse
	if err := c.GetJSON(ctx, accountsECSPath, url.Values{"clusterARN": {clusterARN}}, &resp); err != nil {
		return "", err
	}
	if resp.StackLink == "" {
		return "", fmt.Errorf("ARMO returned no stack link for cluster %s", clusterARN)
	}
	return resp.StackLink, nil
}

// registerCluster onboards the cluster the same way the ARMO UI does and
// returns the stack link. A cluster that is already registered is left as it
// is (created is false). Otherwise POST /accounts/ecs registers it; that is
// processed asynchronously, so the stack link is then polled every interval,
// up to timeout, while it answers "not found" (created is true).
func registerCluster(ctx context.Context, c *apiclient.Client, clusterARN string, timeout, interval time.Duration) (link string, created bool, err error) {
	wrap := func(err error) error {
		return fmt.Errorf("registering cluster %s with ARMO: %w", clusterARN, err)
	}

	link, err = getStackLink(ctx, c, clusterARN)
	if err == nil {
		return link, false, nil
	}
	if !isNotFound(err) {
		return "", false, wrap(err)
	}

	if err := c.PostJSON(ctx, accountsECSPath, nil, map[string]string{"clusterARN": clusterARN}, nil); err != nil {
		return "", false, wrap(err)
	}

	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		link, err = getStackLink(ctx, c, clusterARN)
		if err == nil {
			return link, true, nil
		}
		// From here on the registration exists (or is being processed), so
		// every failure reports created=true and the caller can undo it.
		if !isNotFound(err) {
			return "", true, wrap(err)
		}
		if time.Now().After(deadline) {
			return "", true, fmt.Errorf("cluster %s was not registered with ARMO within %s: %w", clusterARN, timeout, err)
		}
		select {
		case <-ctx.Done():
			return "", true, ctx.Err()
		case <-ticker.C:
		}
	}
}

// deregisterCluster asks ARMO to remove the cluster (the Accounts page).
// ARMO processes the removal asynchronously and answers 200 whether or not
// the cluster was registered; use isRegistered to tell.
func deregisterCluster(ctx context.Context, c *apiclient.Client, clusterARN string) error {
	resp, err := c.Do(ctx, http.MethodDelete, accountsECSPath, nil, map[string]string{"clusterARN": clusterARN})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("removing cluster %s from ARMO: HTTP %d: %s", clusterARN, resp.StatusCode, string(body))
	}
	return nil
}

// listedCluster returns ARMO's entry for the cluster from the registered
// clusters list, or nil when it is not registered. Unlike the stack link
// call it has no side effect.
func listedCluster(ctx context.Context, c *apiclient.Client, clusterARN string) (map[string]any, error) {
	res, err := c.ListPaged(ctx, accountsECSPath+"/list", nil, apiclient.ListOpts{Method: "POST", Body: map[string]any{}})
	if err != nil {
		return nil, err
	}
	for _, it := range res.Items {
		item, _ := it.(map[string]any)
		if arn, _ := item["clusterARN"].(string); arn == clusterARN {
			return item, nil
		}
	}
	return nil, nil
}

// deregisterAndWait removes a registered cluster from ARMO and waits until
// it is gone from the list, so that a connect right afterwards does not race
// the removal. It returns false, nil when the cluster was not registered.
func deregisterAndWait(ctx context.Context, c *apiclient.Client, clusterARN string, timeout, interval time.Duration) (bool, error) {
	entry, err := listedCluster(ctx, c, clusterARN)
	if err != nil {
		return false, err
	}
	if entry == nil {
		return false, nil
	}
	if err := deregisterCluster(ctx, c, clusterARN); err != nil {
		return false, err
	}
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-ticker.C:
		}
		entry, err := listedCluster(ctx, c, clusterARN)
		if err != nil {
			return true, fmt.Errorf("ARMO accepted the removal of cluster %s, but checking that it is gone failed: %w", clusterARN, err)
		}
		if entry == nil {
			return true, nil
		}
		if time.Now().After(deadline) {
			return true, fmt.Errorf("ARMO accepted the removal of cluster %s but still lists it after %s; check again with 'armoctl ecs cluster status'", clusterARN, timeout)
		}
	}
}

func isNotFound(err error) bool {
	var ce *clierr.Error
	return errors.As(err, &ce) && ce.Code == clierr.CodeNotFound
}
