package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/yintamaa/gh-assistant/internal/bind"
	"github.com/yintamaa/gh-assistant/internal/config"
)

func (a *app) bind(ctx context.Context, args []string) error {
	fs := a.newFlags("bind")
	dryRun := fs.Bool("dry-run", false, "print the drafted profile without saving it (the default)")
	write := fs.Bool("write", false, "save the drafted profile to the local config")
	id := fs.String("id", "", "profile ID (default: the repository name)")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageError{"usage: gh assistant bind <owner/repo> [--dry-run | --write] [--id ID]"}
	}
	if *dryRun && *write {
		return usageError{"--dry-run and --write are mutually exclusive"}
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	ident := a.identity(ctx, cfg, true)
	d, err := bind.Bind(ctx, a.client, pos[0], bind.Options{ID: *id, Login: ident.Login, Workdir: cfg.Workdir()})
	if err != nil {
		return err
	}
	if existing, ok := cfg.Profiles[d.Profile.ID]; ok && *write {
		return fmt.Errorf("profile %q already exists (upstream %s); pick another --id or edit the config", d.Profile.ID, existing.Upstream)
	}
	if *asJSON {
		if err := a.printJSON(d); err != nil {
			return err
		}
	} else {
		a.printDraft(d)
	}
	if !*write {
		fmt.Fprintf(a.stdout, "\nNot saved. Re-run with --write to add profile %q to %s.\n", d.Profile.ID, a.configFile())
		return nil
	}
	if err := config.AddProfile(a.configFile(), d.Profile); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "\nSaved profile %q to %s.\n", d.Profile.ID, a.configFile())
	return nil
}

func (a *app) printDraft(d *bind.Draft) {
	w := a.stdout
	fmt.Fprintf(w, "Profile draft for %s (id %q)\n\n", d.Profile.Upstream, d.Profile.ID)
	data, _ := json.MarshalIndent(d.Profile, "", "  ")
	fmt.Fprintln(w, string(data))
	fmt.Fprintln(w, "\nEvidence:")
	for _, e := range d.Evidence {
		fmt.Fprintf(w, "  - %s\n", e)
	}
	if len(d.Sources) > 0 {
		fmt.Fprintln(w, "\nRead:")
		for _, s := range d.Sources {
			fmt.Fprintf(w, "  - %s\n", s)
		}
	}
	fmt.Fprintln(w, "\nFork:")
	switch {
	case d.Fork.Exists:
		fmt.Fprintf(w, "  %s (%s)\n", d.Fork.FullName, d.Fork.URL)
	case d.Fork.Command != "":
		fmt.Fprintf(w, "  none yet; create it with (bind never runs it): %s\n", d.Fork.Command)
	default:
		fmt.Fprintln(w, "  not checked")
	}
	state := "missing; would clone into it"
	if d.CheckoutExists {
		state = "exists"
	}
	fmt.Fprintf(w, "\nCheckout: %s (%s)\n", d.Checkout, state)
	fmt.Fprintln(w, "Review scan.paths, scan.keywords and verify before relying on this profile.")
	if len(d.Warnings) > 0 {
		fmt.Fprintln(w, "\nWarnings:")
		for _, wn := range d.Warnings {
			fmt.Fprintf(w, "  ! %s\n", wn)
		}
	}
}
