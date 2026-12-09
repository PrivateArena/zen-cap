module zen-cap

go 1.24.0

require (
	github.com/JohannesKaufmann/html-to-markdown v1.6.0
	github.com/asticode/go-astiav v0.41.0
	github.com/jezek/xgbutil v0.0.0-20260124183602-9fd151d6a51a
	golang.design/x/clipboard v0.7.1
	golang.org/x/image v0.28.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/PuerkitoBio/goquery v1.9.2 // indirect
	github.com/andybalholm/cascadia v1.3.2 // indirect
	golang.org/x/exp/shiny v0.0.0-20250606033433-dcc06ee1d476 // indirect
	golang.org/x/mobile v0.0.0-20250606033058-a2a15c67f36f // indirect
	golang.org/x/net v0.25.0 // indirect
	golang.org/x/sys v0.38.0 // indirect
	golang.org/x/text v0.31.0 // indirect
)

require (
	github.com/asticode/go-astikit v0.42.0 // indirect
	github.com/jezek/xgb v1.3.0
)

require autodsl v0.0.0

// The automation script language lives in a nested pure-Go module (plan
// ARCHITECTURE_PLAN_autopad-gui-script-editor.md §4); cmd/autopad (step 12) and
// cmd/autobox (step 6) re-point at the same local directory as their steps arrive.
replace autodsl => ./pkg/autodsl
