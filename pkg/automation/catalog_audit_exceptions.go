package automation

// catalog_audit_exceptions.go lists the (action, field) pairs the AST audit in
// catalog_reads_audit_test.go finds READ but deliberately does NOT DOCUMENT.
// An entry is only allowed here when the read is not a real input to that
// action — a defensive touch, a value overwritten before use, or a field the
// code reads only to hand to another action's path. Every entry needs the
// WHY on the same line. The ideal state of this file is an empty map.
var auditExceptions = map[string][]string{
	// (none: every field the audit found is a real input and is now documented
	// in pkg/autodsl/catalog.go — the step-5 audit found 11 such fields and
	// all 11 were documented, so there is nothing to excuse here)
}
