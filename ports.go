package main

import (
	"fmt"
	"strconv"
)

// Valid TCP/UDP port range.
const (
	minPort = 1
	maxPort = 65535
)

// parseValidPort is the single decimal port parser every port setting goes
// through. It does no trimming: callers that tolerate surrounding spaces trim
// first. A non-numeric (or int-overflowing) value returns the underlying
// *strconv.NumError unchanged; a number outside minPort..maxPort returns a
// plain range error.
func parseValidPort(s string) (uint16, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, err
	}
	if n < minPort || n > maxPort {
		return 0, fmt.Errorf("port %d out of range %d-%d", n, minPort, maxPort)
	}
	return uint16(n), nil
}
