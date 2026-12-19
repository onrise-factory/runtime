package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	spike "github.com/onrise-factory/runtime/spike/dsse"
	external "github.com/secure-systems-lab/go-securesystemslib/dsse"
)

func main() { os.Exit(run()) }
func run() int {
	outDir := flag.String("out-dir", "", "output directory")
	verify := flag.Bool("verify", false, "verify exported envelope")
	envelopePath := flag.String("envelope", "", "envelope file")
	publicKeyPath := flag.String("public-key", "", "public key file")
	flag.Parse()
	if *verify {
		data, err := os.ReadFile(*envelopePath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		keyHex, err := os.ReadFile(*publicKeyPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		pub, err := hex.DecodeString(string(trimSpace(keyHex)))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		var envelope external.Envelope
		if err := json.Unmarshal(data, &envelope); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if spike.VerifySample(context.Background(), &envelope, pub) != nil {
			fmt.Println("valid: rejected")
			return 1
		}
		fmt.Println("valid: accepted")
		return 0
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	envelope, err := spike.SignSample(key)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if spike.VerifySample(context.Background(), &envelope, pub) != nil {
		return 1
	}
	fmt.Println("valid: accepted")
	payload := envelope
	decoded, _ := base64.StdEncoding.DecodeString(payload.Payload)
	decoded[len(decoded)-2] = ' '
	payload.Payload = base64.StdEncoding.EncodeToString(decoded)
	if spike.VerifySample(context.Background(), &payload, pub) == nil {
		return 1
	}
	fmt.Println("payload-byte: rejected")
	signature := envelope
	signature.Signatures = append([]external.Signature(nil), envelope.Signatures...)
	sig, _ := base64.StdEncoding.DecodeString(signature.Signatures[0].Sig)
	sig[0] ^= 1
	signature.Signatures[0].Sig = base64.StdEncoding.EncodeToString(sig)
	if spike.VerifySample(context.Background(), &signature, pub) == nil {
		return 1
	}
	fmt.Println("signature: rejected")
	wrong, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return 2
	}
	if spike.VerifySample(context.Background(), &envelope, wrong) == nil {
		return 1
	}
	fmt.Println("wrong-key: rejected")
	if *outDir != "" {
		data, err := json.Marshal(envelope)
		if err != nil {
			return 2
		}
		if err := os.MkdirAll(*outDir, 0700); err != nil {
			return 2
		}
		if err := os.WriteFile(filepath.Join(*outDir, "envelope.json"), append(data, '\n'), 0600); err != nil {
			return 2
		}
		if err := os.WriteFile(filepath.Join(*outDir, "public-key.hex"), []byte(hex.EncodeToString(pub)+"\n"), 0600); err != nil {
			return 2
		}
	}
	return 0
}
func trimSpace(data []byte) []byte {
	for len(data) > 0 && (data[len(data)-1] == '\n' || data[len(data)-1] == ' ') {
		data = data[:len(data)-1]
	}
	return data
}
