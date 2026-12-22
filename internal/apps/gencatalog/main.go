// Command gencatalog writes framework/catalog.md from the embedded page library. Run it with go generate ./internal/apps.
package main

import (
	"log"
	"os"

	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/apps"
)

func main() {
	lib, err := elements.New(elements.FS())
	if err != nil {
		log.Fatal(err)
	}
	cat, err := apps.LoadViewCatalog(lib)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("framework/catalog.md", cat.Markdown(), 0o644); err != nil {
		log.Fatal(err)
	}
}
