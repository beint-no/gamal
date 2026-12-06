package proxy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/beint-no/gamal/internal/version"
)

// ImageName is the local Docker image gamal recognises as gamal-proxy.
const ImageName = "gamal-proxy"

// The image is this binary on an empty base. It keeps what the kamal-proxy image promises: the
// command is on PATH as kamal-proxy and it runs as user 1001, the owner of an existing
// kamal-proxy-config volume.
const dockerfile = `FROM scratch
COPY rootfs/ /
COPY --chown=1001:1001 writable/ /
ENV HOME=/home/kamal-proxy PATH=/usr/local/bin
USER 1001:1001
EXPOSE 80 443
LABEL org.opencontainers.image.title="gamal-proxy" org.opencontainers.image.version="%s"
CMD ["kamal-proxy", "run"]
`

var caBundles = []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/cert.pem"}

// imageCommand builds the Docker image from the running binary, so a host needs only this file
// and Docker to install the proxy.
func imageCommand(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("image", stderr)
	tag := fs.String("tag", ImageName+":"+version.Version, "Name and tag of the image to build")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if runtime.GOOS != "linux" {
		return errors.New("the image holds this binary, so build it with the Linux binary (make proxy)")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	var bundle string
	for _, candidate := range caBundles {
		if _, err := os.Stat(candidate); err == nil {
			bundle = candidate
			break
		}
	}
	if bundle == "" {
		return errors.New("no CA certificate bundle found on this host; the proxy needs one to reach Let's Encrypt")
	}

	dir, err := os.MkdirTemp("", "gamal-proxy-image")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, d := range []struct {
		path string
		mode os.FileMode
	}{
		{"rootfs/usr/local/bin", 0o755},
		{"rootfs/etc/ssl/certs", 0o755},
		{"writable/tmp", 0o700},
		{"writable/home/kamal-proxy/.config/kamal-proxy", 0o700},
	} {
		if err := os.MkdirAll(filepath.Join(dir, d.path), 0o755); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Join(dir, d.path), d.mode); err != nil {
			return err
		}
	}
	if err := copyFile(self, filepath.Join(dir, "rootfs/usr/local/bin/kamal-proxy"), 0o755); err != nil {
		return err
	}
	if err := copyFile(bundle, filepath.Join(dir, "rootfs/etc/ssl/certs/ca-certificates.crt"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), fmt.Appendf(nil, dockerfile, version.Version), 0o644); err != nil {
		return err
	}

	build := exec.Command("docker", "build", "--quiet", "--tag", *tag, dir)
	build.Stderr = stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("docker build: %w", err)
	}
	fmt.Fprintln(stdout, *tag)
	return nil
}

func copyFile(from, to string, mode os.FileMode) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}
