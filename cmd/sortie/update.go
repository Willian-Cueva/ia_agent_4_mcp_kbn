package main

import (
	"context"
	"fmt"
	"io"
)

func runUpdate(_ context.Context, _ []string, _ io.Writer, stderr io.Writer) int {
	fmt.Fprintln(stderr, "sortie update: not available in this build") //nolint:errcheck // stderr write failure is unrecoverable
	return 1
}
