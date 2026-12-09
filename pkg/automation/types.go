package automation

import "autodsl"

// The automation script *language* — the wire types, the action catalog, and
// (from later plan steps) validation, lint and node-preserving editing — lives
// in the nested pure-Go module pkg/autodsl (module path `autodsl`), so
// cmd/autopad can share it without inheriting this module's cgo/FFmpeg graph.
//
// These are aliases, not wrappers, on purpose:
//   - zero call-site churn: every `automation.Step` in the engine, the API and
//     the tests keeps compiling untouched;
//   - one type identity for both transports (HTTP decode and YAML load) and for
//     the GUI: an automation.Step IS an autodsl.Step, so nothing has to be
//     converted at the module boundary and no reflection-based helper (json
//     tag walking in particular) can observe a difference.
type Step = autodsl.Step

type Script = autodsl.Script

type WindowTarget = autodsl.WindowTarget

// TargetConfig is the YAML-level mirror of target.Config. It stays an alias for
// the same two reasons; the "avoid an import cycle" note on the original
// definition still applies inside autodsl (which imports no zen-cap package).
type TargetConfig = autodsl.TargetConfig
