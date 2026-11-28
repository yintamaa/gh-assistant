package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/bind"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/console"
	"github.com/yintamaa/gh-assistant/internal/pipeline"
)

const defaultServeAddr = "127.0.0.1:7777"

// serve runs the local web console until interrupted.
func (a *app) serve(ctx context.Context, args []string) error {
	fs := a.newFlags("serve")
	addr := fs.String("addr", defaultServeAddr, "listen address (loopback unless --allow-remote)")
	allowRemote := fs.Bool("allow-remote", false, "allow a non-loopback --addr (anyone who can reach it and has the token can act as you)")
	open := fs.Bool("open", false, "open the console in the default browser")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usageError{"usage: gh assistant serve [--addr 127.0.0.1:7777] [--open]"}
	}
	addrSet := false
	fs.Visit(func(f *flag.Flag) { addrSet = addrSet || f.Name == "addr" })
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return usageError{fmt.Sprintf("--addr %q: %v", *addr, err)}
	}
	var allowed []string
	if !console.IsLoopback(host) {
		if !addrSet || !*allowRemote {
			return usageError{fmt.Sprintf("--addr %s is not a loopback address; the console acts with your GitHub account, so it only listens on 127.0.0.1 unless you pass --allow-remote as well", *addr)}
		}
		if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
			allowed = []string{"*"}
		} else {
			allowed = []string{host}
		}
		fmt.Fprintln(a.stderr, "warning: listening on a non-loopback address; anyone who can reach it and has the token can act as you")
	}
	if cfg, err := config.Load(a.configFile()); err != nil {
		fmt.Fprintln(a.stderr, "warning:", err)
	} else {
		for _, w := range cfg.Warnings {
			fmt.Fprintln(a.stderr, "warning:", w)
		}
	}
	userHome, _ := os.UserHomeDir()
	// The app's identity cache is not safe for concurrent use; actions
	// arrive on concurrent requests.
	var mu sync.Mutex
	srv, err := console.New(console.Options{
		Home: a.home, ConfigPath: a.configFile(), Version: version, UserHome: userHome, AllowedHosts: allowed,
		Engine: func(ctx context.Context, cfg *config.Loaded) (*pipeline.Engine, error) {
			mu.Lock()
			defer mu.Unlock()
			return a.engine(ctx, cfg, false, "")
		},
		Bind: func(ctx context.Context, cfg *config.Loaded, upstream, id string) (*bind.Draft, error) {
			mu.Lock()
			ident := a.identity(ctx, cfg, true)
			mu.Unlock()
			return bind.Bind(ctx, a.client, upstream, bind.Options{ID: id, Login: ident.Login, Workdir: cfg.Workdir()})
		},
		Catalogs: func() *agents.Catalogs { return &agents.Catalogs{Timeout: agents.DefaultCatalogTimeout} },
	})
	if err != nil {
		return err
	}
	defer srv.Close()
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	srv.Listening(ln.Addr())
	url := fmt.Sprintf("http://%s/?token=%s", ln.Addr().String(), srv.Token())
	fmt.Fprintf(a.stdout, "gh-assistant console: %s\n(the token in the URL is your session; Ctrl-C to stop)\n", url)
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	if *open {
		if err := openBrowser(url); err != nil {
			fmt.Fprintln(a.stderr, "warning: could not open a browser:", err)
		}
	}
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return hs.Shutdown(sctx)
}

// openBrowser opens url with the platform's opener; nothing else is run.
func openBrowser(url string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	return exec.Command(name, url).Start()
}
