// openapi-ui serves the local OpenAPI spec and signs same-origin API requests.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/openshift-online/rosa-seaplane-api/clientset/transport"
	"github.com/swaggest/swgui/v5/static"
	"github.com/vearutop/statigz"
)

//go:embed guided.html guided.js guided.css infrastructure.js configurations.js inventory.js
//go:embed seaplane.svg
//go:embed index.html features.html console.css console.js shell.js create.js aws.js roles.json changes.js fields.js ui.js manage.js account.js resources.js access.js cedar.js builder.js
var ui embed.FS

type session struct {
	Host, Profile, Region, Account, ARN, Token string
	Target                                     *url.URL
	discovery                                  *awsDiscovery
	guided                                     *guidedServer
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write console response: %v", err)
	}
}

func closeResponse(res *http.Response) {
	if err := res.Body.Close(); err != nil {
		log.Printf("close upstream response: %v", err)
	}
}

func main() {
	port := flag.Int("port", 8282, "loopback port")
	spec := flag.String("spec", "../../api/v1alpha1/public/openapi.yaml", "OpenAPI spec")
	flag.Parse()

	target, err := url.Parse(os.Getenv("API_URL"))
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		log.Fatal("API_URL must be an HTTPS base URL")
	}
	s := session{
		Target: target, Token: rand.Text(),
		Profile: os.Getenv("AWS_PROFILE"), Region: os.Getenv("AWS_REGION"),
	}
	if s.Profile == "" || s.Region == "" {
		log.Fatal("AWS_PROFILE and AWS_REGION are required")
	}
	cfg, err := config.LoadDefaultConfig(context.Background(), config.WithSharedConfigProfile(s.Profile), config.WithRegion(s.Region))
	if err != nil {
		log.Fatal("Could not load AWS configuration. Check AWS_PROFILE and AWS_REGION.")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	caller, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	cancel()
	if err != nil {
		log.Fatal("Could not verify the AWS caller. Check your credentials and STS connectivity.")
	}
	s.Account, s.ARN = aws.ToString(caller.Account), aws.ToString(caller.Arn)
	if expected := os.Getenv("EXPECTED_ACCOUNT_ID"); expected != "" && s.Account != expected {
		log.Fatal("The AWS caller account does not match EXPECTED_ACCOUNT_ID. Check AWS_PROFILE.")
	}

	s.discovery = newAWSDiscovery(cfg)
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		log.Fatal(err)
	}
	s.Host = listener.Addr().String()

	// API Gateway supplies the caller identity headers from the signature.
	signer := transport.New(nil, cfg, s.Region, "", "")
	s.guided = newGuidedServer(s, cfg, signer)
	server := &http.Server{Handler: s.handler(*spec, signer), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("Local OpenAPI UI at http://%s (%s)", s.Host, s.Region)
	log.Fatal(server.Serve(listener))
}

func (s session) handler(spec string, signer http.RoundTripper) http.Handler {
	page := template.Must(template.ParseFS(ui, "index.html", "features.html", "guided.html"))
	mux := http.NewServeMux()
	render := func(w http.ResponseWriter, r *http.Request) {
		nonce := rand.Text()
		policy := "default-src 'self'; script-src 'self' 'nonce-" + nonce + "'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'"
		if r.URL.Path == "/features" {
			policy += "; connect-src 'none'"
		}
		w.Header().Set("Content-Security-Policy", policy)
		data := struct {
			session
			Path, Nonce string
			Groups      []featureGroup
		}{s, r.URL.Path, nonce, featureGroups}
		if err := page.Execute(w, data); err != nil {
			log.Print(err)
		}
	}
	mux.HandleFunc("GET /{$}", render)
	mux.HandleFunc("GET /account", render)
	mux.HandleFunc("GET /access", render)
	mux.HandleFunc("GET /features", render)
	mux.HandleFunc("GET /swagger", render)
	mux.HandleFunc("GET /seaplane.svg", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, ui, "seaplane.svg") })
	mux.HandleFunc("GET /infrastructure", render)
	mux.Handle("GET /guided", http.RedirectHandler("/infrastructure", http.StatusFound))
	mux.HandleFunc("GET /configurations.js", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, ui, "configurations.js") })
	mux.HandleFunc("GET /infrastructure.js", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, ui, "infrastructure.js") })
	mux.HandleFunc("GET /guided.js", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, ui, "guided.js") })
	mux.HandleFunc("GET /guided.css", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, ui, "guided.css") })
	for _, file := range []string{"inventory.js", "console.css", "ui.js", "manage.js", "account.js", "access.js", "resources.js", "console.js", "shell.js", "create.js", "aws.js", "roles.json", "changes.js", "fields.js", "cedar.js", "builder.js"} {
		mux.HandleFunc("GET /"+file, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, ui, file)
		})
	}
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", statigz.FileServer(static.FS)))
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, spec)
	})

	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(s.Target)
			// Only sign API headers. Drop browser cookies, credentials and the local token.
			r.Out.Header = make(http.Header)
			for _, name := range []string{"Accept", "Content-Type", "If-Match"} {
				if value := r.In.Header.Get(name); value != "" {
					r.Out.Header.Set(name, value)
				}
			}
		},
		Transport: signer,
	}
	protected := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.Token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-OpenAPI-Token")), []byte(s.Token)) != 1 {
				http.Error(w, "Reload the local OpenAPI UI", http.StatusForbidden)
				return
			}
			next(w, r)
		}
	}
	if s.guided != nil {
		mux.HandleFunc("POST /local/guided/check", protected(s.guided.check))
		mux.HandleFunc("POST /local/guided/run", protected(s.guided.run))
		mux.HandleFunc("GET /local/guided/status", protected(s.guided.status))
	}
	if s.discovery != nil {
		for _, name := range []string{"vpcs", "subnets", "role-prefixes", "role-sets", "oidc-providers", "worker-profiles", "network-stacks", "regional-subnets"} {
			mux.HandleFunc("GET /local/aws/"+name, protected(s.discovery.suggestions))
		}
	}
	shell := &clusterShell{platform: s.Target, signer: signer, profile: s.Profile, region: s.Region}
	mux.HandleFunc("POST /local/shell", protected(shell.serve))
	cedar := newCedarEditor()
	mux.HandleFunc("GET /local/cedar/actions", protected(cedar.actions))
	mux.HandleFunc("POST /local/cedar/validate", protected(cedar.validate))
	mux.HandleFunc("/api/v0/", protected(func(w http.ResponseWriter, r *http.Request) {
		// The signer buffers the request body to hash it.
		r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
		proxy.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); r.Host != s.Host || (origin != "" && origin != "http://"+s.Host) {
			http.Error(w, "Local requests only", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}
