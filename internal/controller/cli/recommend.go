package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/HamzaGbada/orca/internal/modules/recommend"
)

// recommendCmd is orca recommend (07 §4, step 96): volumes for data that
// lives in containers' writable layers. Recommendations only: Orca never
// moves data.
func recommendCmd(*flag.FlagSet) func(context.Context, *env) error {
	return func(ctx context.Context, e *env) error {
		inv, err := e.svc.Inventory.Collect(ctx)
		if err != nil {
			return err
		}
		printWarnings(e, inv.Warnings)
		r, err := e.svc.Recommend.Recommend(ctx, inv)
		if err != nil {
			return err
		}
		printWarnings(e, r.Warnings)
		if e.json {
			return writeJSON(e.stdout, r)
		}
		writeRecommendations(e.stdout, r)
		return nil
	}
}

func writeRecommendations(w io.Writer, r recommend.Report) {
	if len(r.Recommendations) == 0 {
		fmt.Fprintf(w, "No recommendations: no container keeps persistent-looking, copied-up or large data in its writable layer (%d checked).\n", r.Checked)
		return
	}
	for i, rec := range r.Recommendations {
		if i > 0 {
			fmt.Fprintln(w)
		}
		name := rec.Container
		if rec.Project != "" {
			name += " (project " + rec.Project + ")"
		}
		switch rec.Kind {
		case recommend.Persistent:
			fmt.Fprintf(w, "%d. %s: this data appears persistent.\n", i+1, name)
			fmt.Fprintf(w, "   It writes under %s, which no volume covers: the data is lost with the container.\n", rec.Path)
		case recommend.CopyOnWrite:
			fmt.Fprintf(w, "%d. %s: large files of its image were modified (copy-on-write).\n", i+1, name)
			fmt.Fprintf(w, "   Writable layer %s. A change to a file of the image copies the whole file into it:\n", size(rec.WritableLayer))
			for _, f := range rec.Files {
				fmt.Fprintf(w, "     %s  %s, modified %s\n", f.Path, size(f.Size), ago(f.Modified))
			}
		case recommend.LargeLayer:
			fmt.Fprintf(w, "%d. %s: large generated data detected.\n", i+1, name)
			fmt.Fprintf(w, "   Writable layer %s, its image %s.\n", size(rec.WritableLayer), size(rec.ImageSize))
		}
		if rec.Deleted > 0 {
			fmt.Fprintf(w, "   It deleted %d files of its image: they still take space in the image (deleting in a container frees nothing).\n", rec.Deleted)
		}
		if len(rec.Written) > 0 {
			dirs := make([]string, len(rec.Written))
			for j, d := range rec.Written {
				dirs[j] = fmt.Sprintf("%s (%d)", d.Path, d.Changes)
			}
			fmt.Fprintf(w, "   Most written: %s\n", strings.Join(dirs, ", "))
		}
		fmt.Fprintf(w, "   Current: container writable layer\n   Recommended: %s\n", rec.Recommended)
	}
	fmt.Fprintf(w, "\n%d containers checked. Orca never moves data: change the container's mounts (compose file, docker run -v) and copy the data yourself.\n", r.Checked)
}
