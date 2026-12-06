package proxy

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/beint-no/gamal/internal/version"
)

const dockerfile = `FROM scratch
COPY gamal /usr/local/bin/gamal
COPY ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENV PATH=/usr/local/bin GAMAL_PROXY_DATA=/data
EXPOSE 80 443
LABEL org.opencontainers.image.title="gamal-proxy" org.opencontainers.image.version="%s"
ENTRYPOINT ["/usr/local/bin/gamal", "proxyd"]
CMD ["run", "--log-dir", "/var/log/gamal-proxy"]
`

var caBundles = []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/cert.pem"}

// WriteImageContext writes the Docker build context of the proxy image as a tar stream: this
// binary, the certificate authorities it trusts, and a Dockerfile on an empty base.
func WriteImageContext(w io.Writer) error {
	if runtime.GOOS != "linux" {
		return errors.New("the proxy image holds the gamal binary, so it can only be built by gamal running on Linux")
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
		return errors.New("no CA certificate bundle found; the proxy needs one to reach Let's Encrypt")
	}

	archive := tar.NewWriter(w)
	content := fmt.Appendf(nil, dockerfile, version.Version)
	if err := archive.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o644, Size: int64(len(content))}); err != nil {
		return err
	}
	if _, err := archive.Write(content); err != nil {
		return err
	}
	if err := addFile(archive, self, "gamal", 0o755); err != nil {
		return err
	}
	if err := addFile(archive, bundle, "ca-certificates.crt", 0o644); err != nil {
		return err
	}
	return archive.Close()
}

func addFile(archive *tar.Writer, from, name string, mode int64) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := archive.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data))}); err != nil {
		return err
	}
	_, err = archive.Write(data)
	return err
}
