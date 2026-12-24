package main

import (
	"os"

	"github.com/KaraBala10/chatbang-pro/internal/app"
)

var version = "dev"

func main() {
	os.Exit(app.Run(version, os.Args))
}
