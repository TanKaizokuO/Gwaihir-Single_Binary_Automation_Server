// Package gwaihir holds the licence texts that travel inside the program.
package gwaihir

import _ "embed"

// License is the licence of Gwaihir.
//
//go:embed LICENSE
var License string

// Notices are the licences of the linked libraries and of Huginn.
//
//go:embed THIRD_PARTY_NOTICES.md
var Notices string
