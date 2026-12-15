// Command profilesign generates keys and signs the Melyqon remote profile.
//
//	profilesign gen                      -> prints PRIVATE and PUBLIC (base64)
//	profilesign sign profile.json        -> writes profile.json.sig (needs MELYQON_PROFILE_SIGNING_KEY)
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: profilesign gen | sign <file>")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "gen":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			panic(err)
		}
		fmt.Println("PRIVATE (keep secret, store as GitHub secret MELYQON_PROFILE_SIGNING_KEY):")
		fmt.Println(base64.StdEncoding.EncodeToString(priv))
		fmt.Println("PUBLIC (store as GitHub variable MELYQON_PROFILE_PUBLIC_KEY):")
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
	case "sign":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: profilesign sign <file>")
			os.Exit(2)
		}
		key, err := base64.StdEncoding.DecodeString(os.Getenv("MELYQON_PROFILE_SIGNING_KEY"))
		if err != nil || len(key) != ed25519.PrivateKeySize {
			fmt.Fprintln(os.Stderr, "MELYQON_PROFILE_SIGNING_KEY missing or invalid")
			os.Exit(1)
		}
		raw, err := os.ReadFile(os.Args[2])
		if err != nil {
			panic(err)
		}
		sig := ed25519.Sign(ed25519.PrivateKey(key), raw)
		if err := os.WriteFile(os.Args[2]+".sig", []byte(base64.StdEncoding.EncodeToString(sig)), 0o644); err != nil {
			panic(err)
		}
	default:
		os.Exit(2)
	}
}
