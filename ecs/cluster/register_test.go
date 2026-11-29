package cluster

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/armosec/armoctl/internal/apiclient"
)

const testClusterARN = "arn:aws:ecs:us-east-1:123456789012:cluster/my-cluster"

type accountsCalls struct {
	gets, posts, deletes int32
	deleteBody           atomic.Value
}

// fakeAccounts serves /api/v1/accounts/ecs: POST answers postStatus, DELETE
// answers deleteStatus, the n-th GET answers getStatuses[n] (the last repeats).
func fakeAccounts(t *testing.T, postStatus, deleteStatus int, getStatuses ...int) (*apiclient.Client, *accountsCalls) {
	t.Helper()
	calls := &accountsCalls{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/accounts/ecs" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		switch r.Method {
		case http.MethodPost:
			atomic.AddInt32(&calls.posts, 1)
			w.WriteHeader(postStatus)
		case http.MethodDelete:
			atomic.AddInt32(&calls.deletes, 1)
			body, _ := io.ReadAll(r.Body)
			calls.deleteBody.Store(string(body))
			if r.URL.Query().Get("clusterARN") != "" {
				t.Errorf("DELETE must send the ARN in the body, not the query")
			}
			w.WriteHeader(deleteStatus)
		case http.MethodGet:
			if got := r.URL.Query().Get("clusterARN"); got != testClusterARN {
				t.Errorf("clusterARN = %q", got)
			}
			n := int(atomic.AddInt32(&calls.gets, 1)) - 1
			if n >= len(getStatuses) {
				n = len(getStatuses) - 1
			}
			w.WriteHeader(getStatuses[n])
			_, _ = w.Write([]byte(`{"stackLink":"https://example"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return apiclient.New(apiclient.Config{BaseURL: srv.URL, AccessKey: "K", CustomerGUID: "G"}), calls
}

func register(c *apiclient.Client) (string, bool, error) {
	return registerCluster(context.Background(), c, testClusterARN, 40*time.Millisecond, 5*time.Millisecond)
}

func TestRegister_NewCluster_PostsThenPollsUntilFound(t *testing.T) {
	c, calls := fakeAccounts(t, 200, 200, 404, 404, 200)
	link, created, err := register(c)
	if err != nil || !created || link != "https://example" {
		t.Fatalf("got %q, %v, %v; want the link, created", link, created, err)
	}
	if calls.posts != 1 || calls.gets != 3 {
		t.Errorf("posts=%d gets=%d; want 1 and 3", calls.posts, calls.gets)
	}
}

func TestRegister_AlreadyRegistered_NoPost(t *testing.T) {
	c, calls := fakeAccounts(t, 500, 200, 200)
	link, created, err := register(c)
	if err != nil || created || link != "https://example" {
		t.Fatalf("got %q, %v, %v; want the link, not created", link, created, err)
	}
	if calls.posts != 0 {
		t.Errorf("posts=%d; an already registered cluster must not be re-registered", calls.posts)
	}
}

func TestRegister_GetAuthError_NoPost(t *testing.T) {
	c, calls := fakeAccounts(t, 200, 200, 401)
	_, created, err := register(c)
	if err == nil || created || calls.posts != 0 {
		t.Fatalf("err=%v created=%v posts=%d; want an error, not created, no POST", err, created, calls.posts)
	}
}

func TestRegister_PostFails_NotCreated(t *testing.T) {
	c, calls := fakeAccounts(t, 500, 200, 404)
	_, created, err := register(c)
	if err == nil || created || calls.gets != 1 {
		t.Fatalf("err=%v created=%v gets=%d; want an error, not created, no polling", err, created, calls.gets)
	}
}

func TestRegister_Timeout_ReportsCreated(t *testing.T) {
	c, _ := fakeAccounts(t, 200, 200, 404)
	_, created, err := register(c)
	if err == nil || !strings.Contains(err.Error(), testClusterARN) || !created {
		t.Fatalf("err=%v created=%v; want a timeout naming the ARN, with created so the caller undoes it", err, created)
	}
}

func TestDeregister_SendsARNInBody(t *testing.T) {
	c, calls := fakeAccounts(t, 200, 200)
	if err := deregisterCluster(context.Background(), c, testClusterARN); err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	raw, _ := calls.deleteBody.Load().(string)
	if err := json.Unmarshal([]byte(raw), &body); err != nil || body["clusterARN"] != testClusterARN {
		t.Errorf("DELETE body = %q; want JSON with clusterARN", raw)
	}

	c, _ = fakeAccounts(t, 200, 500)
	if err := deregisterCluster(context.Background(), c, testClusterARN); err == nil {
		t.Error("server error: expected an error")
	}
}

// fakeList serves the registered-clusters list and DELETE. The cluster is
// listed while listed is true, and for staleLists more list calls after a
// DELETE (ARMO removes it asynchronously).
func fakeList(t *testing.T, listed bool, staleLists int32) (*apiclient.Client, *int32) {
	t.Helper()
	var deletes, remaining int32
	var state atomic.Bool
	state.Store(listed)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			atomic.AddInt32(&deletes, 1)
			atomic.StoreInt32(&remaining, staleLists)
			state.Store(false)
		case strings.HasSuffix(r.URL.Path, "/accounts/ecs/list"):
			items := []map[string]any{{"clusterARN": "arn:aws:ecs:us-east-1:123456789012:cluster/other"}}
			if state.Load() || atomic.AddInt32(&remaining, -1) >= 0 {
				items = append(items, map[string]any{"clusterARN": testClusterARN, "operatorStatus": "HEALTHY"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"response": items, "total": map[string]any{"value": len(items)}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return apiclient.New(apiclient.Config{BaseURL: srv.URL, AccessKey: "K", CustomerGUID: "G"}), &deletes
}

func TestDeregisterAndWait(t *testing.T) {
	ctx := context.Background()

	c, deletes := fakeList(t, true, 2)
	done, err := deregisterAndWait(ctx, c, testClusterARN, time.Second, 5*time.Millisecond)
	if err != nil || !done || *deletes != 1 {
		t.Errorf("registered: got %v, %v, deletes=%d; want true, nil, 1", done, err, *deletes)
	}

	c, deletes = fakeList(t, false, 0)
	done, err = deregisterAndWait(ctx, c, testClusterARN, time.Second, 5*time.Millisecond)
	if err != nil || done || *deletes != 0 {
		t.Errorf("not registered: got %v, %v, deletes=%d; want false, nil and no DELETE", done, err, *deletes)
	}

	c, _ = fakeList(t, true, 1000)
	if _, err := deregisterAndWait(ctx, c, testClusterARN, 30*time.Millisecond, 5*time.Millisecond); err == nil {
		t.Error("still listed after the timeout: expected an error")
	}
}
