// Package permlearn classifies permission prompts and automatic denials into
// stable, redacted patterns. testdata/cases.json is the versioned master
// contract shared with the workflow-kit implementation. Command classification
// is pure. ParseAtRoot resolves filesystem identity. The recorder writes
// bounded, sanitized metadata under the authenticated gate
// root, keeps no decisions, and never offers automatic allow or tool
// generation for hard risk classes. A reader is other only for plain
// relative paths inside the working tree; symlinks are a static-parser limit.
// Unknown commands retain structural words and *** instead of argument values.
package permlearn
