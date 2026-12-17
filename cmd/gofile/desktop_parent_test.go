package main

import "testing"

func TestParseDesktopParentPID(t *testing.T) {
	tests := map[string]bool{
		"":       false,
		"0":      false,
		"1":      false,
		"-5":     false,
		"abc":    false,
		"123456": true,
	}
	for value, expected := range tests {
		t.Setenv(desktopParentPIDEnv, value)
		if _, ok := parseDesktopParentPID(); ok != expected {
			t.Errorf("parseDesktopParentPID() with %q = %v, want %v", value, ok, expected)
		}
	}
}
