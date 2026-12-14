// The Markdown report: a summary of wins, levels and losses, then for each
// section its setup, one chart and one table per unit, and every run.

package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// renderOptions are the reader's choices.
type renderOptions struct {
	Baseline string  // series to compare against; "" picks one (baselineSeries)
	Level    float64 // differences within this fraction count as level
	Noisy    float64 // runs spread wider than this fraction are flagged
	Inputs   []string
}

// chartFile is one SVG chart the report links to.
type chartFile struct {
	Name string
	SVG  []byte
}

// render returns the report's Markdown and the charts it links to.
func (r *Report) render(o renderOptions) ([]byte, []chartFile) {
	var b strings.Builder
	var charts []chartFile
	fmt.Fprintf(&b, "# %s\n\n", r.Title)
	fmt.Fprintf(&b, "Made by `benchreport` from %s.\n\n", codeList(o.Inputs))
	b.WriteString(howToRead(o))

	b.WriteString("## Summary\n\n")
	for _, s := range r.Sections {
		b.WriteString(summaryLine(s, o))
	}
	b.WriteString("\n")

	for i, s := range r.Sections {
		primary := primarySeries(s.Series)
		baseline := baselineSeries(s.Series, o.Baseline, primary)
		fmt.Fprintf(&b, "## %s\n\n", s.Title)
		fmt.Fprintf(&b, "Source: %s", codeList(s.Sources))
		if s.Command != "" {
			fmt.Fprintf(&b, ". Command: `%s`", s.Command)
		}
		fmt.Fprintf(&b, ". %s.\n\n", runsPhrase(s))
		if len(s.Meta) > 0 {
			b.WriteString("Setup:\n\n")
			for _, m := range s.Meta {
				fmt.Fprintf(&b, "- %s\n", m)
			}
			b.WriteString("\n")
		}
		for _, u := range s.units() {
			rows := rowsOf(s, u)
			name := fmt.Sprintf("chart-%02d-%s.svg", i+1, u.Name)
			charts = append(charts, chartFile{Name: name, SVG: renderChart(s, u, rows)})
			fmt.Fprintf(&b, "![%s, %s](%s)\n\n", mdText(s.Title), u.Label, name)
			writeTable(&b, s, u, rows, primary, baseline, o)
		}
		writeRuns(&b, s)
	}
	return []byte(b.String()), charts
}

// howToRead explains the numbers once, at the top.
func howToRead(o renderOptions) string {
	return fmt.Sprintf(`How to read it: each number is the median of a variant's runs (the lower
middle one for an even count, as the scripts compute it). A ratio is the
DistCache build divided by the other variant. The verdict compares the
DistCache build with the baseline: *level* when the two differ by less than
%.0f%% or by less than the spread of either one's runs, where the spread is
(slowest - fastest) / median. Spreads above %.0f%% are marked *noisy*: rerun
those rows before drawing conclusions. For latency and memory rows lower is
better, so a ratio below 1 is ahead.

`, o.Level*100, o.Noisy*100)
}

// summaryLine counts the verdicts of one section.
func summaryLine(s *Section, o renderOptions) string {
	primary := primarySeries(s.Series)
	baseline := baselineSeries(s.Series, o.Baseline, primary)
	if primary == "" || baseline == "" {
		return fmt.Sprintf("- **%s**: %d rows, nothing to compare.\n", mdText(s.Title), len(s.Rows))
	}
	var ahead, level, behind, noisy int
	for _, r := range s.Rows {
		switch _, v := compare(r, primary, baseline, o.Level); v {
		case VerdictAhead:
			ahead++
		case VerdictLevel:
			level++
		case VerdictBehind:
			behind++
		}
		if rowSpread(r) > o.Noisy {
			noisy++
		}
	}
	line := fmt.Sprintf("- **%s**: %s against %s: ahead on %d, level on %d, behind on %d of %d rows",
		mdText(s.Title), displayName(primary), displayName(baseline), ahead, level, behind, ahead+level+behind)
	if noisy > 0 {
		line += fmt.Sprintf("; %d noisy", noisy)
	}
	return line + ".\n"
}

// runsPhrase says how many runs the medians come from.
func runsPhrase(s *Section) string {
	lo, hi := math.MaxInt, 0
	for _, r := range s.Rows {
		for _, c := range r.cells {
			lo, hi = min(lo, len(c.Runs)), max(hi, len(c.Runs))
		}
	}
	switch {
	case hi <= 1:
		return "One run per cell, so no spread is known"
	case lo == hi:
		return fmt.Sprintf("Median of %d runs", hi)
	}
	return fmt.Sprintf("Medians of %d to %d runs", lo, hi)
}

// rowsOf returns the section's rows in unit u.
func rowsOf(s *Section, u Unit) []*Row {
	var out []*Row
	for _, r := range s.Rows {
		if r.Unit == u {
			out = append(out, r)
		}
	}
	return out
}

// hasGroups reports whether any row has a load besides its test.
func hasGroups(rows []*Row) bool {
	for _, r := range rows {
		if r.Group != "" {
			return true
		}
	}
	return false
}

// rowSpread is the widest spread of any cell in the row.
func rowSpread(r *Row) float64 {
	w := 0.0
	for _, c := range r.cells {
		w = max(w, c.Spread())
	}
	return w
}

// writeTable writes the medians of one unit, the primary build's ratio to
// every other variant, the verdict against the baseline and the spread.
func writeTable(b *strings.Builder, s *Section, u Unit, rows []*Row, primary, baseline string, o renderOptions) {
	groups := hasGroups(rows)
	var others []string
	for _, ser := range s.Series {
		if ser != primary && primary != "" {
			others = append(others, ser)
		}
	}
	if groups {
		b.WriteString("| Load ")
	}
	b.WriteString("| Test |")
	align := "|"
	if groups {
		align += "---|"
	}
	align += "---|"
	for _, ser := range s.Series {
		fmt.Fprintf(b, " %s |", mdText(displayName(ser)))
		align += "---:|"
	}
	for _, ser := range others {
		fmt.Fprintf(b, " %s ÷ %s |", mdText(displayName(primary)), mdText(displayName(ser)))
		align += "---:|"
	}
	if baseline != "" && primary != "" {
		fmt.Fprintf(b, " Against %s |", mdText(displayName(baseline)))
		align += "---|"
	}
	b.WriteString(" Spread |\n")
	b.WriteString(align)
	b.WriteString("---:|\n")

	for _, r := range rows {
		if groups {
			fmt.Fprintf(b, "| %s ", mdText(r.Group))
		}
		fmt.Fprintf(b, "| %s |", mdText(r.Test))
		for _, ser := range s.Series {
			if c := r.Cell(ser); c != nil {
				fmt.Fprintf(b, " %s |", formatValue(c.Median()))
			} else {
				b.WriteString(" — |")
			}
		}
		for _, ser := range others {
			p, q := r.Cell(primary), r.Cell(ser)
			if p != nil && q != nil && q.Median() != 0 {
				fmt.Fprintf(b, " %.2f |", p.Median()/q.Median())
			} else {
				b.WriteString(" — |")
			}
		}
		if baseline != "" && primary != "" {
			_, v := compare(r, primary, baseline, o.Level)
			fmt.Fprintf(b, " %s |", v)
		}
		w := rowSpread(r)
		note := ""
		if w > o.Noisy {
			note = " noisy"
		}
		fmt.Fprintf(b, " %.1f%%%s |\n", w*100, note)
	}
	b.WriteString("\n")
	if u.LowerBetter {
		fmt.Fprintf(b, "Values in %s; lower is better.\n\n", u.Label)
	} else {
		fmt.Fprintf(b, "Values in %s; higher is better.\n\n", u.Label)
	}
}

// writeRuns lists every run, so the report shows what was measured and not
// only the medians.
func writeRuns(b *strings.Builder, s *Section) {
	groups := hasGroups(s.Rows)
	b.WriteString("<details><summary>Every run</summary>\n\n")
	if groups {
		b.WriteString("| Load ")
	}
	b.WriteString("| Test |")
	for _, ser := range s.Series {
		fmt.Fprintf(b, " %s |", mdText(displayName(ser)))
	}
	b.WriteString("\n|")
	if groups {
		b.WriteString("---|")
	}
	b.WriteString("---|")
	for range s.Series {
		b.WriteString("---|")
	}
	b.WriteString("\n")
	for _, r := range s.Rows {
		if groups {
			fmt.Fprintf(b, "| %s ", mdText(r.Group))
		}
		fmt.Fprintf(b, "| %s |", mdText(r.Test))
		for _, ser := range s.Series {
			c := r.Cell(ser)
			if c == nil {
				b.WriteString(" — |")
				continue
			}
			runs := make([]string, len(c.Runs))
			for i, v := range c.Runs {
				runs[i] = formatValue(v)
			}
			fmt.Fprintf(b, " %s |", strings.Join(runs, " / "))
		}
		b.WriteString("\n")
	}
	b.WriteString("\n</details>\n\n")
}

// formatValue prints a number the way the tables do: whole numbers with
// thousands separators, small fractions with two significant decimals.
func formatValue(v float64) string {
	switch a := math.Abs(v); {
	case a >= 99.95 || v == math.Trunc(v):
		return groupThousands(int64(math.Round(v)))
	case a >= 9.995:
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// groupThousands writes n with a comma every three digits.
func groupThousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var out strings.Builder
	for i, ch := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(ch)
	}
	if neg {
		return "-" + out.String()
	}
	return out.String()
}

// mdText makes s safe inside a Markdown table cell.
func mdText(s string) string {
	return strings.ReplaceAll(s, "|", `\|`)
}

// codeList formats file names as inline code, comma separated.
func codeList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = "`" + n + "`"
	}
	return strings.Join(q, ", ")
}
