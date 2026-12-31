// Command karl is a command-line client whose commands are generated at
// runtime from an OpenAPI/Swagger specification. See cmd for the CLI wiring.
package main

import "github.com/mchlumsky/karl/cmd"

func main() {
	cmd.Execute()
}
