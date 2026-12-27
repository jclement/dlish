// Command dlish downloads web video with yt-dlp and files it by rules.
// This file only parses the command line; wiring lives in internal packages.
package main

import (
	"fmt"
	"os"
)

// version is set by the release build through -ldflags.
var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println("dlish", version)
		return
	}
	fmt.Fprintln(os.Stderr, "usage: dlish version\n\nThe server is not built yet; see DESIGN.md.")
	os.Exit(2)
}
