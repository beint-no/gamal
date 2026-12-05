package hooks

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/gitinfo"
)

func Exists(cfg *config.Config, name string) bool {
	_, err := os.Stat(filepath.Join(cfg.Root, cfg.HooksPath, name))
	return err == nil
}

func Run(ctx context.Context, cfg *config.Config, name, performer string, extra map[string]string) error {
	path := filepath.Join(cfg.Root, cfg.HooksPath, name)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cmd := exec.CommandContext(ctx, path)
	cmd.Dir = cfg.Root
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), env(cfg, performer, extra)...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("hook %q failed: %w", name, err)
	}
	return nil
}

func env(cfg *config.Config, performer string, extra map[string]string) []string {
	if performer == "" {
		performer = gitinfo.Email(cfg.Root)
		if performer == "" {
			performer = os.Getenv("USER")
		}
	}
	kv := map[string]string{
		"KAMAL_RECORDED_AT":     "",
		"KAMAL_PERFORMER":       performer,
		"KAMAL_VERSION":         cfg.Version,
		"KAMAL_SERVICE_VERSION": cfg.Service + "@" + cfg.AbbreviatedVersion(),
		"KAMAL_SERVICE":         cfg.Service,
		"GAMAL_VERSION":         cfg.Version,
		"GAMAL_SERVICE":         cfg.Service,
	}
	if cfg.Destination != "" {
		kv["KAMAL_DESTINATION"] = cfg.Destination
		kv["GAMAL_DESTINATION"] = cfg.Destination
	}
	maps.Copy(kv, extra)
	out := make([]string, 0, len(kv))
	for k, v := range kv {
		if v == "" {
			continue
		}
		out = append(out, k+"="+v)
	}
	return out
}
