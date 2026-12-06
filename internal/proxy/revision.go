package proxy

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/beint-no/gamal/internal/version"
)

//go:embed *.go
var sources embed.FS

// The proxy image is tagged with a revision of the proxy itself, so a gamal release that
// leaves the proxy alone does not ask for the proxy to be replaced.
func init() { version.ProxyRevision = revision() }

// revision hashes what the proxy is built from: its sources, the Go version and its modules.
func revision() string {
	hash := sha256.New()
	names, _ := fs.Glob(sources, "*.go")
	slices.Sort(names)
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, _ := sources.ReadFile(name)
		hash.Write([]byte(name))
		hash.Write(data)
	}
	hash.Write([]byte(runtime.Version()))
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			hash.Write([]byte(dep.Path + "@" + dep.Version))
		}
	}
	return hex.EncodeToString(hash.Sum(nil))[:12]
}
