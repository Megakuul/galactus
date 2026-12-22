package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
)

// toolEnv turns the test binary into a small program for jobs to run on a
// node, the way fakecli turns it into an agent CLI. The suite needs an HTTP
// server on the node for previews and cannot assume one is installed.
const toolEnv = "GALACTUS_E2E_TOOL"

func runTool(tool string) int {
	switch tool {
	case "httpd":
		return toolHTTPD()
	}
	fmt.Fprintf(os.Stderr, "e2e tool: unknown tool %q\n", tool)
	return 2
}

// toolHTTPD is the "dev server" of the preview scenario. It serves a page
// with a marker, echoes request headers and sets cookies a hostile or naive
// app might set.
func toolHTTPD() int {
	addr := "127.0.0.1:" + os.Getenv("GALACTUS_E2E_PORT")
	marker := os.Getenv("GALACTUS_E2E_MARKER")
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><title>preview</title><h1>%s</h1>", marker)
	})
	mux.HandleFunc("/headers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"host": r.Host, "headers": r.Header, "query": r.URL.RawQuery})
	})
	mux.HandleFunc("/setcookie", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "app", Value: "1", Path: "/", Domain: "preview.test"})
		http.SetCookie(w, &http.Cookie{Name: "galactus_session", Value: "forged", Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "galactus_preview", Value: "forged", Path: "/"})
		fmt.Fprint(w, "cookies set")
	})
	fmt.Println("listening on " + addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
