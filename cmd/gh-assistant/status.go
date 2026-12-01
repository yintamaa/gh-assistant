package main

import (
	"fmt"
	"text/tabwriter"

	"github.com/yintamaa/gh-assistant/internal/state"
)

func (a *app) status(args []string) error {
	fs := a.newFlags("status")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	store := state.Store{Dir: a.home}
	jobs, errs := store.List()
	if *asJSON {
		out := struct {
			Jobs   []state.Job `json:"jobs"`
			Errors []string    `json:"errors,omitempty"`
		}{Jobs: jobs}
		if out.Jobs == nil {
			out.Jobs = []state.Job{}
		}
		for _, e := range errs {
			out.Errors = append(out.Errors, e.Error())
		}
		return a.printJSON(out)
	}
	if len(jobs) == 0 {
		fmt.Fprintf(a.stdout, "no jobs in %s/jobs\n", a.home)
	} else {
		tw := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "JOB\tSTAGE\tSTATUS\tRISK\tPR\tUPDATED\tTITLE / REASON")
		for _, j := range jobs {
			pr := "-"
			if j.PR > 0 {
				pr = fmt.Sprintf("#%d", j.PR)
			}
			status := j.Status
			if status == "" {
				status = "planned"
			}
			level := "-"
			if j.Risk != nil {
				level = j.Risk.Level
			}
			text := truncate(j.Title, 60)
			if j.Reason != "" {
				text = truncate(j.Reason, 80)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", j.ID, j.Stage, status, level, pr, j.UpdatedAt.Local().Format("2006-01-02 15:04"), text)
		}
		tw.Flush()
	}
	for _, e := range errs {
		fmt.Fprintln(a.stderr, "warning: skipped", e)
	}
	return nil
}
