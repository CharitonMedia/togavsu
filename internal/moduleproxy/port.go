// Package moduleproxy defines the shared module egress proxy protocol.
package moduleproxy

// Port is the core egress proxy port that module containers use.
const Port = "3128"

// CoreAlias exists only on the modules Docker network, for listener binding.
const CoreAlias = "togavsu-core-modules"
