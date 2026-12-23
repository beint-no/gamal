package docker

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/beint-no/gamal/internal/config"
)

func boolFlag(name string, v bool) []string {
	if v {
		return []string{"--" + name}
	}
	return []string{"--" + name + "=false"}
}

func seconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + "s"
}

func ExtractVersion(name, prefix string) string {
	if ver, ok := strings.CutPrefix(name, prefix+"-"); ok {
		return ver
	}
	return ""
}

// ExtraNetworks is every role `options.network` besides the shared network.
func ExtraNetworks(cfg *config.Config) []string {
	seen := map[string]struct{}{cfg.Network: {}}
	var out []string
	for _, r := range cfg.Roles {
		networks, isList := r.Options["network"].([]any)
		if !isList {
			networks = []any{r.Options["network"]}
		}
		for _, network := range networks {
			n := config.Stringify(network)
			if _, ok := seen[n]; ok || n == "" {
				continue
			}
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}
