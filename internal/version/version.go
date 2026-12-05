package version

import "runtime"

// Version is the gamal release. Override at link time with
// -ldflags "-X github.com/beint-no/gamal/internal/version.Version=…".
var Version = "0.1.6"

// Protocol is the Kamal configuration/runtime protocol we implement.
// Config minimum_version is checked against this, not the gamal release.
const Protocol = "2.12.0"

func Runtime() string {
	return runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
}
