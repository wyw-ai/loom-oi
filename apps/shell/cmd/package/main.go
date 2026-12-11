// Command package builds a Shell worker and renders its matching OIApp manifest.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"text/template"
)

func build(target, arch, out string) error {
	binary := "oiapp-shell"
	var interpreter string
	switch target {
	case "linux", "darwin":
		interpreter = "Bash"
	case "windows":
		interpreter = "PowerShell 7"
		binary += ".exe"
	default:
		return fmt.Errorf("unsupported Shell OS %q", target)
	}
	manifest, err := template.ParseFiles("app.yaml.tmpl")
	if err != nil {
		return err
	}
	var content bytes.Buffer
	err = manifest.Execute(&content, struct{ Binary, Interpreter string }{binary, interpreter})
	if err != nil {
		return err
	}
	runtimeDir := filepath.Join(out, "runtime")
	if err := os.MkdirAll(runtimeDir, 0755); err != nil {
		return err
	}
	cmd := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(runtimeDir, binary), "./cmd/worker")
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0", "GOOS="+target, "GOARCH="+arch)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "app.yaml"), content.Bytes(), 0644)
}

func main() {
	target := flag.String("os", runtime.GOOS, "target OS (linux, darwin or windows)")
	arch := flag.String("arch", runtime.GOARCH, "target Go architecture")
	out := flag.String("out", "", "output package directory (default dist/shell-<os>)")
	flag.Parse()
	if *out == "" {
		*out = filepath.Join("dist", "shell-"+*target)
	}
	if err := build(*target, *arch, *out); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
