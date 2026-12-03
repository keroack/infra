package strategy

import (
	"path/filepath"
	"strings"
)

func (p *Production) npmGlobalPrefix() string {
	return filepath.Join(p.Layout.State, "user-data", "npm")
}

func (p *Production) npmGlobalBin(platformID string) string {
	if strings.HasPrefix(platformID, "windows-") {
		return p.npmGlobalPrefix()
	}
	return filepath.Join(p.npmGlobalPrefix(), "bin")
}
