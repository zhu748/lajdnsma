package web

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strconv"
)

// The schemas come from the Python release at bfe2ebb. They are embedded so
// the server can publish them without a build-time or runtime Python dependency.

//go:embed apidocs/gateway.json
var gatewayOpenAPI []byte

//go:embed apidocs/vertex.json
var vertexOpenAPI []byte

//go:embed apidocs/swagger.html
var swaggerHTML []byte

//go:embed apidocs/redoc.html
var redocHTML []byte

//go:embed apidocs/oauth2-redirect.html
var oauthRedirectHTML []byte

func registerGatewayDocs(mux *http.ServeMux, dashboardPath string) {
	schema := gatewayOpenAPI
	if dashboardPath != "/" {
		var document map[string]json.RawMessage
		var paths map[string]json.RawMessage
		if json.Unmarshal(schema, &document) == nil && json.Unmarshal(document["paths"], &paths) == nil {
			if _, occupied := paths[dashboardPath]; !occupied {
				switch dashboardPath {
				case "/docs", "/redoc", "/openapi.json", "/docs/oauth2-redirect", "/health":
				default:
					paths[dashboardPath] = paths["/"]
				}
			}
			delete(paths, "/")
			document["paths"], _ = json.Marshal(paths)
			schema, _ = json.Marshal(document)
		}
	}
	registerAPIDocs(mux, schema)
}

// RegisterVertexDocs publishes the independent Vertex service's API contract.
func RegisterVertexDocs(mux *http.ServeMux) {
	registerAPIDocs(mux, vertexOpenAPI)
}

func registerAPIDocs(mux *http.ServeMux, schema []byte) {
	for _, resource := range []struct {
		path, contentType string
		body              []byte
	}{
		{"/openapi.json", "application/json", schema},
		{"/docs", "text/html; charset=utf-8", swaggerHTML},
		{"/redoc", "text/html; charset=utf-8", redocHTML},
		{"/docs/oauth2-redirect", "text/html; charset=utf-8", oauthRedirectHTML},
	} {
		mux.HandleFunc("GET "+resource.path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", resource.contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(resource.body)))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(resource.body)
		})
	}
}
