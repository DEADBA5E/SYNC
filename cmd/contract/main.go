package main

import (
	"io"
	"os"

	"github.com/DEADBA5E/SYNC/internal/command"
	"golang.org/x/tools/txtar"
)

func main() {
	os.Stdout.Write(txtar.Format(&txtar.Archive{Files: []txtar.File{
		{Data: []byte(command.New(io.Discard, io.Discard).Help()), Name: "cli.txt"},
	}}))
}
