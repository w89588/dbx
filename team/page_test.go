package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkbenchServesOnlyTheFixedOptionalBundle(t *testing.T) {
	s, _ := setup(t)
	reqGET := func(path string) string {
		r := req(s, "GET", path, "", "", nil)
		expect(t, r, 200)
		if r.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("workbench response must not be cached")
		}
		return r.Body.String()
	}
	if strings.Contains(reqGET("/"), "/team-assets/workbench.js") {
		t.Fatal("optional script leaked into the default page")
	}
	dir := t.TempDir()
	if _, err := loadWorkbench(dir); err == nil {
		t.Fatal("missing bundle was accepted")
	}
	for _, item := range []string{"workbench.js", "workbench.css", "workers.json"} {
		if err := os.WriteFile(filepath.Join(dir, item), []byte(item), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	s.workbench, err = loadWorkbench(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reqGET("/"), "/team-assets/workbench.js") ||
		reqGET("/team-assets/workbench.js") != "workbench.js" ||
		reqGET("/team-assets/workbench.css") != "workbench.css" {
		t.Fatal("incorrect asset responses")
	}
	for _, path := range []string{"/team-assets/workers.json", "/team-assets/workbench.js?file=other"} {
		expect(t, req(s, "GET", path, "", "", nil), 401)
	}
}
