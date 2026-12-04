//go:build !darwin && !linux

package main

func listeners() []listener { return listenersLsof() }
