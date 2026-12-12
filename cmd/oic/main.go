package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/servicecmd"
	"os"
	"slices"
)

type backend struct{ host *oic.Host }

func newBackend(path string) (servicecmd.Backend, error) {
	h, e := oic.New(path)
	if e != nil {
		return nil, e
	}
	return &backend{h}, nil
}
func (b *backend) Run(ctx context.Context) error    { return b.host.Run(ctx) }
func (b *backend) Close(ctx context.Context) error  { return b.host.Close(ctx) }
func (b *backend) Status() any                      { return b.host.Status() }
func (b *backend) Apps() (any, error)               { return b.host.Apps(), nil }
func (b *backend) Load(path string) (any, error)    { return b.host.Load(path) }
func (b *backend) Unload(code string) error         { return b.host.Unload(code) }
func (b *backend) Install(path string) (any, error) { return b.host.Install(path) }
func (b *backend) Uninstall(code string) error      { return b.host.Uninstall(code) }
func (b *backend) Packages() (any, error)           { return b.host.Packages() }
func (b *backend) LocalManage(ctx context.Context, action string, in map[string]any) (any, error) {
	return b.host.LocalManage(ctx, action, in)
}
func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if slices.Contains(os.Args[1:], "--json") {
			_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"error": map[string]any{"code": "OIC_CLI_ERROR", "message": err.Error()}})
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
