//go:build !darwin

package main

func listeners() []listener { return listenersLsof() }
