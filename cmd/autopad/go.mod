module autopad

go 1.24.0

require (
	autodsl v0.0.0
	gioui.org v0.10.1
	github.com/gunir/gio-select v0.2.1
	golang.org/x/image v0.28.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	gioui.org/shader v1.0.8 // indirect
	github.com/go-text/typesetting v0.3.4 // indirect
	golang.org/x/exp/shiny v0.0.0-20250408133849-7e4ce0ab07d0 // indirect
	golang.org/x/net v0.48.0 // indirect
	golang.org/x/sys v0.39.0 // indirect
	golang.org/x/text v0.32.0 // indirect
)

// The shared language kernel (plan §5-D1). A directory replace needs no go.sum entry for
// `autodsl` itself; its own requirement (gopkg.in/yaml.v3) is hashed in cmd/autopad/go.sum.
replace autodsl => ../../pkg/autodsl
