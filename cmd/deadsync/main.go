package main

import (
	"os"

	"github.com/DEADBA5E/SYNC/internal/command"
)

func main() {
	os.Exit(command.New(os.Stdout, os.Stderr).Main())
}
