package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"
)

// Describe is a client-side view. Limit the list and the follow-up event
// queries independently, even if an API server ignores the requested limit.
const (
	describeLimit = 10
	eventLimit    = 50
)

type describedObject struct {
	eventDetails
	Kind     string
	Metadata struct {
		Name, Namespace, UID, CreationTimestamp string
		Labels                                  map[string]string
		OwnerReferences                         []struct{ Kind, Name string }
	}
	Spec    map[string]any
	Status  map[string]any
	Subsets []any // core/v1 Endpoints
}

// core/v1 and events.k8s.io/v1 use different names for the same fields.
type eventDetails struct {
	Type, Reason, Message, Note                       string
	LastTimestamp, DeprecatedLastTimestamp, EventTime string
	Count, DeprecatedCount                            int
	InvolvedObject, Regarding                         struct{ UID, Kind, Name string }
	Series                                            struct {
		Count            int
		LastObservedTime string
	}
}

func (e eventDetails) writeEvent(b *strings.Builder) {
	when := cmp.Or(e.Series.LastObservedTime, e.LastTimestamp, e.DeprecatedLastTimestamp, e.EventTime)
	b.WriteString(strings.TrimSpace(strings.Join([]string{when, e.Type, e.Reason}, "  ")))
	if count := cmp.Or(e.Series.Count, e.Count, e.DeprecatedCount); count > 1 {
		fmt.Fprintf(b, " (x%d)", count)
	}
	fmt.Fprintf(b, "  %s", cmp.Or(e.Message, e.Note))
}

func (k guestClient) describe(c command, r resource) (result, error) {
	if !r.allowFullObject() {
		return result{}, fmt.Errorf("%s supports table output only in this console", r.qualified())
	}
	path, query, err := c.target(r)
	if err != nil {
		return result{}, err
	}
	if c.name == "" {
		query.Set("limit", strconv.Itoa(describeLimit))
	}
	raw, err := k.request(path, query, "application/json")
	if err != nil {
		return result{}, err
	}
	var list struct {
		Metadata struct{ Continue string }
		Items    []describedObject
	}
	if c.name != "" {
		list.Items = make([]describedObject, 1)
		err = json.Unmarshal(raw, &list.Items[0])
	} else {
		err = json.Unmarshal(raw, &list)
	}
	if err != nil {
		return result{}, errors.New("invalid Kubernetes object response")
	}
	if len(list.Items) == 0 {
		return result{Text: "No resources found."}, nil
	}
	var out result
	if list.Metadata.Continue != "" || len(list.Items) > describeLimit {
		out.Notice = fmt.Sprintf("Showing up to %d objects. Narrow the query by name, namespace or label.", describeLimit)
	}
	var b strings.Builder
	for i, obj := range list.Items[:min(len(list.Items), describeLimit)] {
		if obj.Metadata.Name == "" {
			return result{}, errors.New("missing Kubernetes object name")
		}
		if i > 0 {
			b.WriteString("\n---\n\n")
		}
		if err := obj.write(&b); err != nil {
			return result{}, err
		}
		if r.Resource == "events" {
			ref := obj.InvolvedObject
			if ref.Name == "" {
				ref = obj.Regarding
			}
			fmt.Fprintf(&b, "Regarding: %s/%s\nEvent: ", ref.Kind, ref.Name)
			obj.writeEvent(&b)
			b.WriteByte('\n')
		} else if !c.hideEvents {
			if err := k.events(&b, obj, r); err != nil {
				if errors.Is(err, errUnauthorized) || k.ctx.Err() != nil {
					return result{}, err
				}
				b.WriteString("Events: unavailable. Check permission to list events.\n")
			}
		}
		if b.Len() > 8<<20 {
			return result{}, errors.New("description exceeds 8 MiB. Narrow the query by name")
		}
	}
	out.Text = strings.TrimSpace(b.String())
	return out, nil
}

// Exclude verbose image inventories and bookkeeping. Pod templates can also
// include last-applied annotations and literal environment variable values.
func trimDescription(value any) {
	switch v := value.(type) {
	case map[string]any:
		delete(v, "managedFields")
		delete(v, "annotations")
		if env, ok := v["env"].([]any); ok {
			for _, item := range env {
				if entry, ok := item.(map[string]any); ok {
					if _, ok := entry["value"]; ok {
						entry["value"] = "[omitted]"
					}
				}
			}
		}
		for _, child := range v {
			trimDescription(child)
		}
	case []any:
		for _, child := range v {
			trimDescription(child)
		}
	}
}

func (obj describedObject) write(b *strings.Builder) error {
	m := obj.Metadata
	fmt.Fprintf(b, "Name: %s\n", m.Name)
	if m.Namespace != "" {
		fmt.Fprintf(b, "Namespace: %s\n", m.Namespace)
	}
	if obj.Kind != "" {
		fmt.Fprintf(b, "Kind: %s\n", obj.Kind)
	}
	if m.CreationTimestamp != "" {
		fmt.Fprintf(b, "Created: %s\n", m.CreationTimestamp)
	}
	for _, owner := range m.OwnerReferences {
		fmt.Fprintf(b, "Owned by: %s/%s\n", owner.Kind, owner.Name)
	}
	delete(obj.Status, "images")
	for _, section := range []struct {
		name string
		data any
		size int
	}{
		{"Labels", m.Labels, len(m.Labels)},
		{"Spec", obj.Spec, len(obj.Spec)},
		{"Status", obj.Status, len(obj.Status)},
		{"Subsets", obj.Subsets, len(obj.Subsets)},
	} {
		if section.size == 0 {
			continue
		}
		trimDescription(section.data)
		text, err := yaml.Marshal(section.data)
		if err != nil {
			return err
		}
		fmt.Fprintf(b, "%s:\n  %s\n", section.name, strings.ReplaceAll(strings.TrimSuffix(string(text), "\n"), "\n", "\n  "))
	}
	return nil
}

func (k guestClient) events(b *strings.Builder, obj describedObject, r resource) error {
	m := obj.Metadata
	if !objectName.MatchString(m.UID) {
		return errors.New("missing object UID")
	}
	path := "/api/v1/events"
	if r.Scope == "Namespaced" {
		if !dnsLabel.MatchString(m.Namespace) {
			return errors.New("invalid namespace for event lookup")
		}
		path = "/api/v1/namespaces/" + m.Namespace + "/events"
	}
	selector := "involvedObject.uid=" + m.UID
	// Kubelet events can use the node name in place of its UID.
	if r.qualified() == "nodes" && objectName.MatchString(m.Name) {
		selector = "involvedObject.kind=Node,involvedObject.name=" + m.Name
	}
	query := url.Values{"fieldSelector": {selector}, "limit": {strconv.Itoa(eventLimit)}}
	raw, err := k.request(path, query, "application/json")
	if err != nil {
		return err
	}
	var events struct {
		Metadata struct{ Continue string }
		Items    []eventDetails
	}
	if err := json.Unmarshal(raw, &events); err != nil {
		return err
	}
	b.WriteString("Events:")
	count := 0
	for _, event := range events.Items {
		uid := event.InvolvedObject.UID
		if uid != m.UID && (r.qualified() != "nodes" || uid != m.Name) {
			continue
		}
		b.WriteString("\n  ")
		event.writeEvent(b)
		count++
		if count == eventLimit {
			break
		}
	}
	if count == 0 {
		b.WriteString(" <none>")
	}
	if events.Metadata.Continue != "" || len(events.Items) > eventLimit {
		b.WriteString("\n  More events available in the terminal.")
	}
	b.WriteByte('\n')
	return nil
}
