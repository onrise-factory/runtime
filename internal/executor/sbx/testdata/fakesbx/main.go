package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

func main() {
	f, err := os.OpenFile(os.Getenv("FAKE_SBX_LOG"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		os.Exit(3)
	}
	b, _ := json.Marshal(os.Args[1:])
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
	if len(os.Args) == 1 {
		return
	}
	switch os.Args[1] {
	case "run":
		if len(os.Args) > 3 {
			_ = os.WriteFile(filepath.Join(os.Args[3], "written-by-guest"), []byte("ok"), 0o600)
		}
	case "exec":
		if os.Getenv("FAKE_SBX_STREAM") == "1" {
			_, _ = os.Stdout.Write([]byte("{\"type\":\"message\"}\n"))
			time.Sleep(2 * time.Second)
		}
	}
}
