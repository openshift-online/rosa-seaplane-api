package main

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Interpret a small grammar. No command, URL or path is passed through to a shell.
type command struct {
	verb, resource, name, namespace string
	output, selector, container     string
	all, hideEvents                 bool
	tail                            int
}

var (
	objectName   = regexp.MustCompile(`^[a-zA-Z0-9]([-a-zA-Z0-9._:]*[a-zA-Z0-9])?$`)
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	resourceName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
)

func parseCommand(line, namespace string) (command, error) {
	c := command{namespace: namespace, tail: 100}
	if c.namespace == "" {
		c.namespace = "default"
	}
	args := strings.Fields(line)
	if len(args) > 0 && (args[0] == "oc" || args[0] == "kubectl") {
		args = args[1:]
	}
	if len(args) == 0 {
		return c, fmt.Errorf("enter a command or type help")
	}
	c.verb, args = args[0], args[1:]
	switch c.verb {
	case "whoami", "api-resources", "connect", "version":
		if len(args) > 0 {
			return c, fmt.Errorf("%s takes no arguments", c.verb)
		}
		return c, nil
	case "get", "logs", "describe":
		err := c.parseArgs(args)
		return c, err
	default:
		return c, fmt.Errorf("unsupported command %q. Type help for browser commands or connect for full terminal access", c.verb)
	}
}

func (c *command) parseArgs(args []string) error {
	var positional []string
	explicitNS := false
	for i := 0; i < len(args); i++ {
		word := args[i]
		if !strings.HasPrefix(word, "-") {
			positional = append(positional, word)
			continue
		}
		if c.verb == "describe" && (word == "--show-events=false" || word == "--show-events=true" || word == "--show-events") {
			c.hideEvents = word == "--show-events=false"
			continue
		}
		if word == "-A" || word == "--all-namespaces" {
			c.all = true
			continue
		}
		key, value, inline := strings.Cut(word, "=")
		if !inline {
			i++
			if i == len(args) || strings.HasPrefix(args[i], "-") {
				return fmt.Errorf("%s requires a value", key)
			}
			value = args[i]
		}
		if value == "" {
			return fmt.Errorf("%s requires a value", key)
		}
		if err := c.option(key, value); err != nil {
			return err
		}
		explicitNS = explicitNS || key == "-n" || key == "--namespace"
	}
	if !dnsLabel.MatchString(c.namespace) || (explicitNS && c.all) {
		return fmt.Errorf("select one valid namespace or use -A")
	}
	return c.operands(positional)
}

func (c *command) operands(positional []string) error {
	if c.verb == "logs" {
		if len(positional) != 1 || c.all {
			return fmt.Errorf("usage: logs POD [-n NAMESPACE] [-c CONTAINER] [--tail N]")
		}
		c.name = strings.TrimPrefix(positional[0], "pod/")
		if c.name == "" {
			return fmt.Errorf("specify a pod name")
		}
	} else {
		if len(positional) < 1 || len(positional) > 2 {
			if c.verb == "describe" {
				return fmt.Errorf("usage: describe RESOURCE [NAME] [-n NAMESPACE | -A] [-l KEY=VALUE] [--show-events=false]")
			}
			return fmt.Errorf("usage: get RESOURCE [NAME] [-n NAMESPACE | -A] [-l KEY=VALUE] [-o wide|json|yaml]")
		}
		resource, name, slash := strings.Cut(positional[0], "/")
		if slash && (len(positional) != 1 || name == "") {
			return fmt.Errorf("use RESOURCE/NAME or RESOURCE NAME")
		}
		c.resource = strings.ToLower(resource)
		if !resourceName.MatchString(c.resource) {
			return fmt.Errorf("invalid resource name")
		}
		if len(positional) == 2 {
			name = positional[1]
		}
		c.name = name
		if name != "" && (c.all || c.selector != "") {
			return fmt.Errorf("use -A and -l only when listing resources")
		}
	}
	if c.name != "" && (len(c.name) > 253 || !objectName.MatchString(c.name)) {
		return fmt.Errorf("invalid object name")
	}
	return nil
}

func (c *command) option(key, value string) error {
	switch {
	case key == "-n" || key == "--namespace":
		c.namespace = value
	case c.verb == "get" && (key == "-o" || key == "--output"):
		if value != "yaml" && value != "json" && value != "wide" {
			return fmt.Errorf("choose wide, json or yaml for output")
		}
		c.output = value
	case (c.verb == "get" || c.verb == "describe") && (key == "-l" || key == "--selector"):
		c.selector = value
	case c.verb == "logs" && (key == "-c" || key == "--container"):
		if !dnsLabel.MatchString(value) {
			return fmt.Errorf("invalid container name")
		}
		c.container = value
	case c.verb == "logs" && key == "--tail":
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 1000 {
			return fmt.Errorf("--tail must be between 1 and 1000")
		}
		c.tail = n
	default:
		return fmt.Errorf("unsupported flag %q for %s", key, c.verb)
	}
	return nil
}

// Only use top-level discovery entries. Never resolve a supplied subresource.
type resource struct {
	Resource string   `json:"resource"`
	Singular string   `json:"singularResource,omitempty"`
	Short    []string `json:"shortNames,omitempty"`
	Scope    string   `json:"scope"`
	Verbs    []string `json:"verbs"`
	Group    string   `json:"group"`
	Version  string   `json:"version"`
}

func (r resource) qualified() string {
	if r.Group == "" {
		return r.Resource
	}
	return r.Resource + "." + r.Group
}

func (r resource) readable() bool {
	switch r.Resource {
	case "secrets", "oauthclients", "oauthaccesstokens", "oauthauthorizetokens", "useroauthaccesstokens":
		return false
	}
	return dnsLabel.MatchString(r.Resource) && dnsLabel.MatchString(r.Version) &&
		(r.Group == "" || resourceName.MatchString(r.Group)) && (r.Scope == "Namespaced" || r.Scope == "Cluster") &&
		(slices.Contains(r.Verbs, "get") || slices.Contains(r.Verbs, "list"))
}

func resolve(resources []resource, name string) (resource, error) {
	alias, group, qualified := strings.Cut(name, ".")
	// Exact names beat shortcuts. Core resources beat the same name in
	// other groups (for example pods and pods.metrics.k8s.io).
	for _, short := range []bool{false, true} {
		var found resource
		for _, r := range resources {
			if qualified && r.Group != group {
				continue
			}
			matches := alias == r.Resource || alias == r.Singular
			if short {
				matches = slices.Contains(r.Short, alias)
			}
			if !matches {
				continue
			}
			if r.Group == "" {
				return r, nil
			}
			if found.Resource != "" {
				return resource{}, fmt.Errorf("ambiguous resource %q. Use RESOURCE.GROUP from api-resources", name)
			}
			found = r
		}
		if found.Resource != "" {
			return found, nil
		}
	}
	return resource{}, fmt.Errorf("unknown or restricted resource %q. Try api-resources", name)
}

func (c command) target(r resource) (string, url.Values, error) {
	prefix := "/api/" + r.Version
	if r.Group != "" {
		prefix = "/apis/" + r.Group + "/" + r.Version
	}
	if r.Scope == "Namespaced" && !c.all {
		prefix += "/namespaces/" + c.namespace
	}
	path := prefix + "/" + r.Resource
	query := url.Values{}
	verb := "list"
	if c.name != "" {
		verb = "get"
		path += "/" + c.name
	} else {
		query.Set("limit", "500")
		if c.selector != "" {
			query.Set("labelSelector", c.selector)
		}
	}
	if !slices.Contains(r.Verbs, verb) {
		return "", nil, fmt.Errorf("%s does not support %s", r.qualified(), verb)
	}
	return path, query, nil
}
