//go:build !linux && !darwin && !windows

package main

func hideTyping(uintptr) (restore func(), terminal bool) { return func() {}, false }
