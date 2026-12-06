package version

import "runtime"

// Version is the gamal release. Override at link time with
// -ldflags "-X github.com/beint-no/gamal/internal/version.Version=…".
var Version = "0.4.0"

func Runtime() string {
	return runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
}
