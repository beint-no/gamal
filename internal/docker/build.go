package docker

import (
	"maps"
	"slices"
	"strings"

	"github.com/beint-no/gamal/internal/config"
)

func Tag(src, dst string) []string {
	return []string{"docker", "tag", src, dst}
}

func Pull(image string) []string {
	return []string{"docker", "pull", image}
}

func DockerVersion() []string    { return []string{"docker", "--version"} }
func BuildxVersion() []string    { return []string{"docker", "buildx", "version"} }
func Push(image string) []string { return []string{"docker", "push", image} }

func NetworkInspect(name string) []string {
	return []string{"docker", "network", "inspect", name, "--format", "{{.Name}}"}
}

func Build(cfg *config.Config, noCache bool) []string {
	var args []string
	if cfg.DockerDriver() {
		// Load into the local engine, then `docker push` only if a remote
		// host still needs the image. Skip BuildKit provenance/SBOM indexes:
		// they wrap the image as an OCI index and force a registry round-trip
		// we do not want on same-host deploys.
		args = []string{"docker", "build"}
	} else {
		args = []string{"docker", "buildx", "build", "--output=type=registry", "--builder", builderName(cfg)}
	}
	if len(cfg.Builder.Arches) > 0 {
		plats := make([]string, 0, len(cfg.Builder.Arches))
		for _, a := range cfg.Builder.Arches {
			plats = append(plats, "linux/"+a)
		}
		args = append(args, "--platform", strings.Join(plats, ","))
	}
	args = append(args, "-t", cfg.AbsoluteImage(), "-t", cfg.LatestImage())
	if cache := cfg.Builder.Cache; cache != nil {
		from, to := cacheSpec(cfg)
		if from != "" {
			args = append(args, "--cache-from", from, "--cache-to", to)
		}
	}
	args = append(args, "--label", "service="+cfg.Service)
	for _, k := range slices.Sorted(maps.Keys(cfg.Builder.Args)) {
		args = append(args, "--build-arg", k+"="+cfg.Builder.Args[k])
	}
	for _, s := range cfg.Builder.Secrets {
		args = append(args, "--secret", "id="+s)
	}
	args = append(args, "--file", cfg.Builder.Dockerfile)
	if cfg.Builder.Target != "" {
		args = append(args, "--target", cfg.Builder.Target)
	}
	if cfg.Builder.SSH != "" {
		args = append(args, "--ssh", cfg.Builder.SSH)
	}
	args = append(args, provenanceArgs(cfg)...)
	args = append(args, sbomArgs(cfg)...)
	if noCache {
		args = append(args, "--no-cache")
	}
	ctx := cfg.Builder.Context
	if ctx == "" {
		ctx = "."
	}
	args = append(args, ctx)
	return args
}

func provenanceArgs(cfg *config.Config) []string {
	if cfg.Builder.Provenance != nil {
		return []string{"--provenance", *cfg.Builder.Provenance}
	}
	if cfg.DockerDriver() {
		return []string{"--provenance", "false"}
	}
	return nil
}

func sbomArgs(cfg *config.Config) []string {
	if cfg.Builder.SBOM != nil {
		return []string{"--sbom", *cfg.Builder.SBOM}
	}
	if cfg.DockerDriver() {
		return []string{"--sbom", "false"}
	}
	return nil
}

func builderName(cfg *config.Config) string {
	if cfg.RegistryIsLoopbackNamed() {
		return "kamal-local-registry-" + cfg.Builder.Driver
	}
	return "kamal-local-" + cfg.Builder.Driver
}

func cacheSpec(cfg *config.Config) (from, to string) {
	c := cfg.Builder.Cache
	if c == nil {
		return "", ""
	}
	switch c.Type {
	case "gha":
		from = "type=gha"
		to = "type=gha"
		if c.Options != "" {
			to += "," + c.Options
		}
	case "registry":
		img := c.Image
		if img == "" {
			img = cfg.Image + "-build-cache"
		}
		ref := img
		if cfg.Registry.Server != "" {
			ref = cfg.Registry.Server + "/" + img
		}
		from = "type=registry,ref=" + ref
		to = "type=registry,ref=" + ref
		if c.Options != "" {
			to += "," + c.Options
		}
	}
	return from, to
}
