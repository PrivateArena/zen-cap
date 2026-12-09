module autobox

go 1.24.0

require (
	autodsl v0.0.0
	github.com/jezek/xgb v1.3.0
	github.com/jezek/xgbutil v0.0.0-20260124183602-9fd151d6a51a
	golang.org/x/image v0.28.0
	gopkg.in/yaml.v3 v3.0.1
)

replace autodsl => ../../pkg/autodsl
