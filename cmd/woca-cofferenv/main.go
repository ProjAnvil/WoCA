// woca-cofferenv resolves a .env file's ${coffer:<key>} expressions in
// memory (the Coffer Go SDK) and prints shell-sourceable lines for
// immediate eval:
//
//	eval "$(woca-cofferenv e2e/regression/ent.env)"
//
// The output carries plaintext — pipe it to eval, never to a log.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	coffer "github.com/ProjAnvil/coffer/sdks/go"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: woca-cofferenv <envfile>")
		os.Exit(2)
	}
	envFile := os.Args[1]
	e := coffer.NewEnvExpander(filepath.Dir(envFile), coffer.Options{})
	kv, err := e.ResolveEnvFile(envFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cofferenv:", err)
		os.Exit(1)
	}
	var b strings.Builder
	for k, v := range kv {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteByte('\'')
		b.WriteString(strings.ReplaceAll(v, "'", `'\''`))
		b.WriteString("'\n")
	}
	fmt.Print(b.String())
}
