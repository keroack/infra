package cli

import (
	"encoding/json"
	"io"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/outdated"
)

// runCatalog reports, for outdated, each version the catalog records against the newest its
// upstream has, asking the internet's upstreams unless the caller gives others.
func runCatalog(args []string, stdout io.Writer, cat *catalog.Catalog, upstreams *outdated.Client) (int, error) {
	if len(args) != 1 || args[0] != "outdated" {
		return 1, Error{Msg: "usage: keroack-provision catalog outdated"}
	}
	if upstreams == nil {
		upstreams = outdated.Default()
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return 0, encoder.Encode(outdated.Check(cat, upstreams))
}
