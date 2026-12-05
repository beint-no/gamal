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
	return strconv.Itoa(int(d.Seconds())) + "s"
}

func ExtractVersion(name, prefix string) string {
	if ver, ok := strings.CutPrefix(name, prefix+"-"); ok {
		return ver
	}
	return ""
}

// ExtraNetworks is every role `options.network` besides the default kamal bridge.
func ExtraNetworks(roles []config.Role) []string {
	seen := map[string]struct{}{config.DockerNetwork: {}}
	var out []string
	for _, r := range roles {
		n, _ := r.Options["network"].(string)
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}
