package main

import "golang.org/x/sys/windows"

// hideTyping stops a terminal from showing what is typed. It reports whether
// the file is a terminal at all.
func hideTyping(fd uintptr) (restore func(), terminal bool) {
	h := windows.Handle(fd)
	var old uint32
	if windows.GetConsoleMode(h, &old) != nil {
		return func() {}, false
	}
	if windows.SetConsoleMode(h, old&^windows.ENABLE_ECHO_INPUT) != nil {
		return func() {}, true
	}
	return func() { _ = windows.SetConsoleMode(h, old) }, true
}
