package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestDescribePod(t *testing.T) {
	const pod = `{"kind":"Pod","metadata":{"name":"web","namespace":"apps","uid":"uid-1","annotations":{"debug":"private"}},"spec":{"containers":[{"name":"web","env":[{"name":"KEY","value":"private"}]}]},"status":{"phase":"Running"}}`
	status, calls := 200, 0
	k := guestClient{ctx: t.Context(), origin: "https://api.demo.example.org", login: &login{}, transport: shellTransport(func(req *http.Request) *http.Response {
		if req.Method != "GET" {
			t.Fatal(req.Method)
		}
		switch req.URL.Path {
		case "/api":
			return reply(200, coreDiscovery)
		case "/apis":
			return reply(200, namedDiscovery)
		case "/api/v1/namespaces/apps/pods/web":
			return reply(200, pod)
		case "/api/v1/namespaces/apps/events":
			calls++
			if q := req.URL.Query(); q.Get("fieldSelector") != "involvedObject.uid=uid-1" || q.Get("limit") != "50" {
				t.Fatal(req.URL)
			}
			return reply(status, `{"items":[
     {"involvedObject":{"uid":"old"},"message":"stale"},
     {"involvedObject":{"uid":"uid-1"},"type":"Warning","reason":"Failed","lastTimestamp":"early","series":{"lastObservedTime":"later","count":3},"message":"retry"}
    ]}`)
		case "/api/v1/pods":
			if q := req.URL.Query(); q.Get("labelSelector") != "app=web" || q.Get("limit") != "10" {
				t.Fatal(req.URL)
			}
			return reply(200, `{"metadata":{"continue":"next"},"items":[`+strings.Repeat(pod+",", 10)+pod+`]}`)
		}
		t.Fatal(req.URL)
		return nil
	})}
	cmd, _ := parseCommand("oc describe po/web -n apps", "default")
	got, err := k.execute(cmd)
	if err != nil || calls != 1 || strings.Contains(got.Text, "private") || strings.Contains(got.Text, "stale") {
		t.Fatalf("describe: %+v %v", got, err)
	}
	for _, part := range []string{"Name: web", "Namespace: apps", "phase: Running", "later  Warning  Failed (x3)  retry"} {
		if !strings.Contains(got.Text, part) {
			t.Fatalf("missing %q in %s", part, got.Text)
		}
	}
	list, _ := parseCommand("describe pods -A -l app=web --show-events=false", "default")
	if got, err := k.execute(list); err != nil || calls != 1 || strings.Count(got.Text, "Name: web") != 10 || got.Notice == "" || strings.Contains(got.Text, "Events:") {
		t.Fatalf("list: %+v %v", got, err)
	}
	status = 403
	if got, err := k.execute(cmd); err != nil || !strings.Contains(got.Text, "Name: web") || !strings.Contains(got.Text, "Events: unavailable") {
		t.Fatalf("forbidden events: %+v %v", got, err)
	}
	status = 401
	if _, err := k.execute(cmd); !errors.Is(err, errUnauthorized) {
		t.Fatalf("expected login refresh, got %v", err)
	}
}

func TestDescribeNodeAndEvent(t *testing.T) {
	k := guestClient{ctx: t.Context(), origin: "https://api.demo.example.org", login: &login{catalog: []resource{
		{Resource: "nodes", Scope: "Cluster", Version: "v1", Verbs: []string{"get"}},
		{Resource: "events", Scope: "Namespaced", Version: "v1", Group: "events.k8s.io", Verbs: []string{"get"}},
	}}, transport: shellTransport(func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/api/v1/nodes/worker":
			return reply(200, `{"metadata":{"name":"worker","uid":"node-1"},"status":{"images":[{"names":["omit"]}]}}`)
		case "/api/v1/events":
			if req.URL.Query().Get("fieldSelector") != "involvedObject.kind=Node,involvedObject.name=worker" {
				t.Fatal(req.URL)
			}
			return reply(200, `{"items":[{"involvedObject":{"uid":"worker"},"type":"Normal","reason":"Ready","count":2}]}`)
		case "/apis/events.k8s.io/v1/namespaces/default/events/ev":
			return reply(200, `{"metadata":{"name":"ev","namespace":"default","uid":"ev-1"},"regarding":{"kind":"Node","name":"worker"},"reason":"Ready","note":"active","deprecatedCount":2}`)
		}
		t.Fatal(req.URL)
		return nil
	})}
	for line, want := range map[string]string{
		"describe nodes worker":            "Normal  Ready (x2)",
		"describe events.events.k8s.io/ev": "Regarding: Node/worker\nEvent: Ready (x2)  active",
	} {
		cmd, _ := parseCommand(line, "default")
		if got, err := k.execute(cmd); err != nil || !strings.Contains(got.Text, want) || strings.Contains(got.Text, "omit") {
			t.Fatalf("%s: %s %v", line, got.Text, err)
		}
	}
}
