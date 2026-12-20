package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"sigs.k8s.io/yaml"
)

const discoveryAccept = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"
const tableAccept = "application/json;g=meta.k8s.io;v=v1;as=Table"

// Aggregated discovery returns the preferred version first. Never use URL
// fragments from aliases, display names or subresource definitions.
func (k guestClient) discover() ([]resource, error) {
	var resources []resource
	for _, path := range []string{"/api", "/apis"} {
		raw, err := k.request(path, nil, discoveryAccept)
		if err != nil {
			return nil, err
		}
		var groups struct {
			Kind  string
			Items []struct {
				Metadata struct{ Name string }
				Versions []struct {
					Version, Freshness string
					Resources          []resource
				}
			}
		}
		if json.Unmarshal(raw, &groups) != nil || groups.Kind != "APIGroupDiscoveryList" {
			return nil, errors.New("the cluster did not return Kubernetes v2 API discovery")
		}
		for _, group := range groups.Items {
			seen := map[string]bool{}
			for _, version := range group.Versions {
				if version.Freshness == "Stale" {
					continue
				}
				for _, r := range version.Resources {
					r.Group, r.Version = group.Metadata.Name, version.Version
					if r.readable() && !seen[r.Resource] {
						resources = append(resources, r)
						seen[r.Resource] = true
					}
				}
			}
		}
	}
	return resources, nil
}

func (k guestClient) execute(c command) (result, error) {
	switch c.verb {
	case "version":
		raw, err := k.request("/version", nil, "application/json")
		if err != nil {
			return result{}, err
		}
		var info struct{ GitVersion, Platform string }
		if json.Unmarshal(raw, &info) != nil || info.GitVersion == "" {
			return result{}, errors.New("no server version in Kubernetes response")
		}
		return result{Text: "Server version: " + info.GitVersion + "  " + info.Platform}, nil
	case "whoami":
		raw, err := k.request("/apis/authentication.k8s.io/v1/selfsubjectreviews", nil, "application/json")
		if err != nil {
			return result{}, err
		}
		var identity struct {
			Status struct{ UserInfo struct{ Username string } }
		}
		if json.Unmarshal(raw, &identity) != nil || identity.Status.UserInfo.Username == "" {
			return result{}, errors.New("no username in Kubernetes identity review")
		}
		return result{Text: identity.Status.UserInfo.Username}, nil
	case "logs":
		query := url.Values{"tailLines": {strconv.Itoa(c.tail)}, "limitBytes": {"1048576"}}
		if c.container != "" {
			query.Set("container", c.container)
		}
		raw, err := k.request("/api/v1/namespaces/"+c.namespace+"/pods/"+c.name+"/log", query, "text/plain")
		return result{Text: string(raw)}, err
	}
	if k.catalog == nil || c.verb == "api-resources" {
		resources, err := k.discover()
		if err != nil {
			return result{}, err
		}
		k.catalog = resources
	}
	if c.verb == "api-resources" {
		return result{Resources: k.catalog}, nil
	}
	r, err := resolve(k.catalog, c.resource)
	if err != nil {
		return result{}, err
	}
	if c.verb == "describe" {
		return k.describe(c, r)
	}
	return k.get(c, r)
}

// A Route may include a private key and custom resources can carry arbitrary
// credentials. Offer server-printed columns for those, not entire objects.
func (r resource) allowFullObject() bool {
	switch r.qualified() {
	case "pods", "nodes", "namespaces", "events", "services", "endpoints", "persistentvolumeclaims",
		"deployments.apps", "replicasets.apps", "statefulsets.apps", "daemonsets.apps",
		"jobs.batch", "cronjobs.batch", "clusteroperators.config.openshift.io",
		"clusterversions.config.openshift.io", "events.events.k8s.io":
		return true
	}
	return false
}

// Table metadata can include sensitive last-applied annotations. Only send
// the cells, column definitions and drill-down identifiers to the browser.
type printedTable struct {
	Columns []struct {
		Name     string `json:"name"`
		Priority int    `json:"priority"`
	} `json:"columnDefinitions"`
	Rows []struct {
		Cells  []any `json:"cells"`
		Object struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
		} `json:"object"`
	} `json:"rows"`
}

func (k guestClient) get(c command, r resource) (result, error) {
	path, query, err := c.target(r)
	if err != nil {
		return result{}, err
	}
	full := c.output == "json" || c.output == "yaml"
	accept := tableAccept
	if full {
		if !r.allowFullObject() {
			return result{}, fmt.Errorf("%s supports table output only in this console", r.qualified())
		}
		accept = "application/json"
	} else if c.all || r.allowFullObject() {
		query.Set("includeObject", "Metadata")
	} else {
		query.Set("includeObject", "None")
	}
	data, err := k.request(path, query, accept)
	if err != nil {
		return result{}, err
	}
	var meta struct {
		Kind     string
		Metadata struct{ Continue string }
	}
	if json.Unmarshal(data, &meta) != nil {
		return result{}, errors.New("invalid Kubernetes response")
	}
	out := result{More: meta.Metadata.Continue != ""}
	if !full {
		if meta.Kind != "Table" {
			return result{}, errors.New("resource does not support Kubernetes table output")
		}
		out.Table = &printedTable{}
		if err := json.Unmarshal(data, out.Table); err != nil {
			return result{}, err
		}
		out.All = c.all && r.Scope == "Namespaced"
		out.Wide = c.output == "wide"
		if r.allowFullObject() {
			out.Resource = r.qualified()
		}
		return out, nil
	}
	if c.output == "yaml" {
		converted, err := yaml.JSONToYAML(data)
		if err != nil {
			return result{}, err
		}
		out.Text = string(converted)
	} else {
		var buf bytes.Buffer
		if err := json.Indent(&buf, data, "", "  "); err != nil {
			return result{}, err
		}
		out.Text = buf.String()
	}
	return out, nil
}
