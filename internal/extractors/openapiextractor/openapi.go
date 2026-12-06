package openapiextractor

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/workspace"
	"gopkg.in/yaml.v3"
)

// OpenAPIExtractor extracts route facts from OpenAPI 3.x spec files (YAML/JSON).
// It performs its own directory scan rather than relying on the engine walker,
// because OpenAPI specs are YAML/JSON files that are typically excluded from the
// main walker by the global *.yml/yaml/json ignore rules.
type OpenAPIExtractor struct{}

// New creates a new OpenAPIExtractor.
func New() *OpenAPIExtractor {
	return &OpenAPIExtractor{}
}

func (e *OpenAPIExtractor) Name() string {
	return "openapi"
}

// Detect returns true if the repository contains any OpenAPI spec files.
func (e *OpenAPIExtractor) Detect(repoPath string) (bool, error) {
	found := false
	err := filepath.WalkDir(repoPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return err
		}
		if d.IsDir() {
			if skipDir(d.Name()) || (path != repoPath && workspace.IsLinkedWorktree(path)) {
				return filepath.SkipDir
			}
			return nil
		}
		if isOpenAPICandidate(path) && hasOpenAPIContent(path) {
			found = true
		}
		return nil
	})
	return found, err
}

// Extract scans the repository for OpenAPI spec files and emits KindRoute facts
// enriched with operationId, summary, tags, and a spec_file back-reference.
// The files argument (from the engine walker) is intentionally ignored because
// YAML files are typically excluded by the global ignore patterns.
func (e *OpenAPIExtractor) Extract(ctx context.Context, repoPath string, _ []string) ([]facts.Fact, error) {
	var allFacts []facts.Fact
	var exposures []gatewayExposure

	err := filepath.WalkDir(repoPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if d.IsDir() {
			if skipDir(d.Name()) || (path != repoPath && workspace.IsLinkedWorktree(path)) {
				return filepath.SkipDir
			}
			return nil
		}

		if !isOpenAPICandidate(path) {
			return nil
		}

		rawRel, relErr := filepath.Rel(repoPath, path)
		if relErr != nil {
			return nil
		}
		relFile := factpath.Slash(rawRel)

		routeFacts, exposed, parseErr := parseSpec(path, relFile)
		if parseErr != nil {
			clilog.Warnf("[openapi-extractor] skipping %s: %v", relFile, parseErr)
			return nil
		}
		allFacts = append(allFacts, routeFacts...)
		exposures = append(exposures, exposed...)
		return nil
	})

	return withGatewayExposures(dropBundledCopies(allFacts), exposures), err
}

// gatewayExposure is one path a gateway facade spec exposes: the path of another
// spec's operations (file, path), reached through the gateway at gatewayPath.
type gatewayExposure struct {
	file, path, gatewayPath, gatewayPrefix string
}

// withGatewayExposures gives the operations a gateway facade exposes the path the
// gateway serves them at. The facade lists `/items` under its gateway prefix `/shop`
// as a reference to the service spec's `/public/items`: a client calls `/shop/items`,
// and the service route it reaches is `/public/items`. A route that declares its own
// gateway path keeps it.
func withGatewayExposures(all []facts.Fact, exposures []gatewayExposure) []facts.Fact {
	if len(exposures) == 0 {
		return all
	}
	by := map[string]gatewayExposure{}
	for _, x := range exposures {
		by[x.file+"\x00"+x.path] = x
	}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindRoute || f.PropString("gateway_path") != "" {
			continue
		}
		if x, ok := by[f.PropString("spec_file")+"\x00"+f.Name]; ok {
			f.Props["gateway_path"] = x.gatewayPath
			f.Props["gateway_prefix"] = x.gatewayPrefix
		}
	}
	return all
}

// bundleDirs name the directories a spec bundler writes its output into: one file
// per spec with every $ref inlined, committed beside the sources it was built from.
var bundleDirs = map[string]bool{"bundled": true, "bundle": true, "dist": true}

// dropBundledCopies removes the routes of a spec that is the bundled output of
// another spec in the repository: it sits under a bundle directory and declares
// exactly the operations (method and path) of a spec outside one. Read twice, every
// operation was a second route at the same path, which doubles route counts and
// gives each client call two matches.
func dropBundledCopies(all []facts.Fact) []facts.Fact {
	ops := map[string][]string{} // spec file -> sorted "METHOD path" keys
	for _, f := range all {
		if f.Kind == facts.KindRoute {
			ops[f.File] = append(ops[f.File], f.PropString("method")+" "+f.Name)
		}
	}
	sources := map[string]bool{}
	for file, keys := range ops {
		sort.Strings(keys)
		if !inBundleDir(file) {
			sources[strings.Join(keys, "\n")] = true
		}
	}
	drop := map[string]bool{}
	for file, keys := range ops {
		if inBundleDir(file) && sources[strings.Join(keys, "\n")] {
			drop[file] = true
		}
	}
	if len(drop) == 0 {
		return all
	}
	kept := all[:0]
	for _, f := range all {
		if !drop[f.File] {
			kept = append(kept, f)
		}
	}
	return kept
}

func inBundleDir(relFile string) bool {
	parts := strings.Split(relFile, "/")
	for _, p := range parts[:len(parts)-1] {
		if bundleDirs[p] {
			return true
		}
	}
	return false
}

// openAPISpec is the minimal structure needed to extract route facts.
type openAPISpec struct {
	OpenAPI string                            `yaml:"openapi"`
	Swagger string                            `yaml:"swagger"`
	Info    openAPIInfo                       `yaml:"info"`
	Paths   map[string]map[string]interface{} `yaml:"paths"`
	Servers []struct {
		URL string `yaml:"url"`
	} `yaml:"servers"`
	BasePath string `yaml:"basePath"` // Swagger 2
}

// openAPIInfo captures the info block, including custom gateway config extensions.
type openAPIInfo struct {
	Title string `yaml:"title"`
	// x-gateway-config is a custom extension that configures the API Gateway.
	// Example: { at-gateway-prefix: "/svc-example" }
	GatewayConfig map[string]interface{} `yaml:"x-gateway-config"`
}

// httpMethods maps lowercase OpenAPI method keys to their canonical HTTP form.
var httpMethods = map[string]string{
	"get":     "GET",
	"post":    "POST",
	"put":     "PUT",
	"patch":   "PATCH",
	"delete":  "DELETE",
	"head":    "HEAD",
	"options": "OPTIONS",
	"trace":   "TRACE",
}

// parseSpec reads and parses a single OpenAPI spec file, returning
// one KindRoute fact per operation defined in the spec.
// It also returns the paths the spec exposes through a gateway as references to
// another spec's operations (see withGatewayExposures).
func parseSpec(absPath, relFile string) ([]facts.Fact, []gatewayExposure, error) {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, nil, err
	}

	var spec openAPISpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return nil, nil, fmt.Errorf("parsing yaml: %w", err)
	}

	if spec.OpenAPI == "" && spec.Swagger == "" {
		return nil, nil, fmt.Errorf("not an OpenAPI spec (missing openapi/swagger field)")
	}

	if len(spec.Paths) == 0 {
		return nil, nil, nil
	}

	// Client specs (e.g. api/openapi/client/svc-foo.yml) represent routes that
	// THIS service calls on ANOTHER service. They are distinct from routes this
	// service serves and must be marked accordingly to avoid polluting routing queries.
	role := "server"
	if isClientSpec(relFile) {
		role = "client"
	}

	// Extract the API Gateway prefix from info.x-gateway-config.
	// When set, the gateway routes requests at "<prefix><path>" to this service.
	gatewayPrefix := ""
	if prefix, ok := spec.Info.GatewayConfig["at-gateway-prefix"].(string); ok {
		gatewayPrefix = strings.TrimRight(prefix, "/")
	}

	serverBase := specServerBase(spec)
	// Who the spec says it describes: its title, and the host its first server is at.
	// A copy of another service's spec says that service's name in one or both.
	title := strings.TrimSpace(spec.Info.Title)
	host := specServerHost(spec)

	specDir := factpath.Dir(relFile)
	var result []facts.Fact
	var exposures []gatewayExposure
	refs := newPathItemResolver(absPath, relFile)

	for path, pathItem := range spec.Paths {
		if pathItem == nil {
			continue
		}
		// A gateway facade lists what it exposes as references to the paths of the
		// service's own spec, which extracts those operations itself.
		if gatewayPrefix != "" {
			if file, target, ok := refs.fullSpecPath(pathItem); ok {
				exposures = append(exposures, gatewayExposure{file: file, path: target, gatewayPath: gatewayPrefix + path, gatewayPrefix: gatewayPrefix})
				continue
			}
		}
		// A path item may be only a `$ref` to one held elsewhere — split specs
		// keep each path in its own file. Its operations are read from there.
		pathItem, itemFile := refs.resolve(pathItem)
		for methodKey, opRaw := range pathItem {
			httpMethod, ok := httpMethods[strings.ToLower(methodKey)]
			if !ok {
				// Non-method keys like "parameters", "summary", "servers" — skip.
				continue
			}

			props := map[string]any{
				"method":         httpMethod,
				facts.PropSource: facts.RouteSourceOpenAPI,
				"spec_file":      relFile,
				"framework":      "openapi",
				"language":       "openapi",
				"role":           role,
			}

			if gatewayPrefix != "" {
				props["gateway_prefix"] = gatewayPrefix
				props["gateway_path"] = gatewayPrefix + path
			}
			if itemFile != "" {
				props["path_item_file"] = itemFile
			}
			if serverBase != "" {
				props["server_base"] = serverBase
			}
			if title != "" {
				props[facts.PropSpecTitle] = title
			}
			if host != "" {
				props[facts.PropSpecServerHost] = host
			}

			if opRaw != nil {
				if opMap, ok := opRaw.(map[string]interface{}); ok {
					if v, ok := opMap["operationId"].(string); ok && v != "" {
						props["operationId"] = v
					}
					if v, ok := opMap["summary"].(string); ok && v != "" {
						props["summary"] = v
					}
					if v, ok := opMap["description"].(string); ok && v != "" {
						props["description"] = v
					}
					if tags, ok := opMap["tags"].([]interface{}); ok && len(tags) > 0 {
						tagStrings := make([]string, 0, len(tags))
						for _, t := range tags {
							if ts, ok := t.(string); ok {
								tagStrings = append(tagStrings, ts)
							}
						}
						if len(tagStrings) > 0 {
							props["tags"] = tagStrings
						}
					}
					// x-gateway-capabilities is a custom extension marking which
					// operations are exposed at the API Gateway and their auth requirements.
					if caps, ok := opMap["x-gateway-capabilities"].(map[string]interface{}); ok {
						if exposed, ok := caps["exposed"].(bool); ok {
							props["exposed"] = exposed
						}
						if auth, ok := caps["auth"].(map[string]interface{}); ok {
							if mode, ok := auth["mode"].(string); ok && mode != "" {
								props["auth_mode"] = mode
							}
						}
					}
				}
			}

			result = append(result, facts.Fact{
				Kind:  facts.KindRoute,
				Name:  path,
				File:  relFile,
				Props: props,
				Relations: []facts.Relation{
					{Kind: facts.RelDeclares, Target: specDir},
				},
			})
		}
	}

	return result, exposures, nil
}

// isClientSpec returns true when the spec file lives inside a "client" (or
// "clients") directory that is itself inside an "openapi" directory. These
// specs describe the API of another service that this repo calls, not routes
// this service serves; read as server routes, they make the repo look like the
// provider of every service it vendors a client for.
// Examples: api/openapi/client/billing.yml, api/openapi/clients/geo.yml,
// packages/x/api/openapi/client/ledger.yml
func isClientSpec(relFile string) bool {
	parts := strings.Split(filepath.ToSlash(relFile), "/")
	for i, part := range parts {
		if (part == "client" || part == "clients") && i > 0 && parts[i-1] == "openapi" {
			return true
		}
	}
	return false
}

// isOpenAPICandidate returns true if the file path looks like an OpenAPI spec
// based on naming conventions, without reading the file.
func isOpenAPICandidate(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".yml" && ext != ".yaml" && ext != ".json" {
		return false
	}

	base := strings.ToLower(filepath.Base(path))

	// Skip oapi-codegen configuration files (e.g. fee.gen.yml).
	if strings.HasSuffix(base, ".gen.yml") || strings.HasSuffix(base, ".gen.yaml") {
		return false
	}
	// A partial file is a fragment meant to be merged into a spec: a set of path
	// items or schemas with no openapi header, read only through the $ref of the
	// spec that pulls it in. Some services name their root spec partial too
	// (service.openapi.partial.yml), with an openapi header and the paths of the whole
	// API, and skipping it by name left that service with no served routes. The
	// header tells them apart.
	if strings.Contains(base, ".partial.") {
		return hasOpenAPIContent(path)
	}

	// Files whose name explicitly references openapi or swagger.
	if strings.Contains(base, "openapi") || strings.Contains(base, "swagger") {
		return true
	}

	// Files located inside a directory segment named "openapi".
	slashPath := filepath.ToSlash(path)
	for _, part := range strings.Split(slashPath, "/") {
		if part == "openapi" {
			return true
		}
	}

	return false
}

// hasOpenAPIContent reads the first 512 bytes of a file and checks for the
// presence of "openapi:" or "swagger:" keys, confirming it's a spec file.
func hasOpenAPIContent(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	content := string(buf[:n])
	return strings.Contains(content, "openapi:") || strings.Contains(content, "swagger:")
}

// skipDir returns true for directories that should never be descended into.
//
// This extractor walks the repo itself rather than consuming the engine's
// ignore-glob-filtered file list, so config.Default().Ignore does NOT apply here
// — every entry it needs must be repeated below. "testdata" is Go's reserved
// fixture directory: those fixtures are whole miniature codebases, and their
// client specs were being attributed to the HOST repo's service (enola's own
// testdata supplied phantom outbound HTTP call sites).
func skipDir(name string) bool {
	switch name {
	case "vendor", "node_modules", ".git", ".enola", "backstage",
		"tmp", "log", "build", ".build", ".gradle", "testdata":
		return true
	}
	return false
}

// specServerBase is the path every server of a spec puts its paths under: the path of
// `servers[].url` (`http://localhost:8080/stores/v1` serves /items at /stores/v1/items),
// or Swagger 2's basePath. "" when the servers disagree or name a host alone.
func specServerBase(spec openAPISpec) string {
	if spec.BasePath != "" {
		return normalizeBase(spec.BasePath)
	}
	base, seen := "", false
	for _, s := range spec.Servers {
		u := s.URL
		if i := strings.Index(u, "://"); i >= 0 {
			u = u[i+3:]
			if j := strings.Index(u, "/"); j >= 0 {
				u = u[j:]
			} else {
				u = ""
			}
		}
		if strings.Contains(u, "{") {
			return "" // a server variable: the base is not known
		}
		b := normalizeBase(u)
		if seen && b != base {
			return ""
		}
		base, seen = b, true
	}
	return base
}

func normalizeBase(p string) string {
	p = strings.TrimRight(strings.TrimSpace(p), "/")
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

// specServerHost is the host of the spec's first server with an absolute URL and no
// variable in its host, lower-cased, or "".
func specServerHost(spec openAPISpec) string {
	for _, srv := range spec.Servers {
		u := srv.URL
		i := strings.Index(u, "://")
		if i < 0 {
			continue
		}
		u = u[i+3:]
		if j := strings.IndexAny(u, "/:"); j >= 0 {
			u = u[:j]
		}
		if u == "" || strings.Contains(u, "{") {
			continue
		}
		return strings.ToLower(u)
	}
	return ""
}
