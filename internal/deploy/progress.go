package deploy

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// Colors for the terminal.
const (
	cReset  = "\x1b[0m"
	cBold   = "\x1b[1m"
	cDim    = "\x1b[2m"
	cRed    = "\x1b[31m"
	cGreen  = "\x1b[32m"
	cYellow = "\x1b[33m"
	cCyan   = "\x1b[36m"
)

func paint(color, s string) string { return color + s + cReset }

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// progress shows one line per handler. On a terminal the lines are printed
// up front with a spinner and rewritten in place as handlers finish; in a
// pipe each completion is printed as it happens.
type progress struct {
	mu      sync.Mutex
	out     io.Writer
	tty     bool
	rows    []progressRow
	index   map[string]int
	done    int
	started time.Time
	stop    chan struct{}
}

type progressRow struct {
	name, typ string
	done      bool
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func newProgress(out io.Writer, handlers []discover.Handler) *progress {
	p := &progress{out: out, tty: isTerminal(out), index: map[string]int{}, started: time.Now(), stop: make(chan struct{})}
	for _, h := range handlers {
		p.rows = append(p.rows, progressRow{name: h.ExportName, typ: manifestType(string(h.Type))})
	}
	sort.SliceStable(p.rows, func(i, j int) bool { return p.rows[i].name < p.rows[j].name })
	for i, r := range p.rows {
		p.index[r.name+":"+r.typ] = i
	}
	if p.tty {
		for _, r := range p.rows {
			fmt.Fprintf(out, "  %s %s\n", paint(cDim, r.name+" ("+r.typ+")"), paint(cCyan, spinnerFrames[0]))
		}
		go p.spin()
	}
	return p
}

func (p *progress) spin() {
	frame := 0
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			frame = (frame + 1) % len(spinnerFrames)
			p.mu.Lock()
			for i, r := range p.rows {
				if r.done {
					continue
				}
				up := len(p.rows) - i
				fmt.Fprintf(p.out, "\x1b[%dA\x1b[2K  %s %s\x1b[%dB\x1b[G", up, paint(cDim, r.name+" ("+r.typ+")"), paint(cCyan, spinnerFrames[frame]), up)
			}
			p.mu.Unlock()
		}
	}
}

func statusLabel(s aws.Status) string {
	switch s {
	case aws.Created:
		return paint(cGreen, "created")
	case aws.Updated:
		return paint(cYellow, "updated")
	}
	return paint(cDim, "unchanged")
}

func shortBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	kb := float64(n) / 1024
	if kb < 1024 {
		return fmt.Sprintf("%.0fKB", kb)
	}
	return fmt.Sprintf("%.1fMB", kb/1024)
}

// complete marks a handler done.
func (p *progress) complete(name string, typ discover.HandlerType, status aws.Status, bundleSize int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := name + ":" + manifestType(string(typ))
	size := ""
	if bundleSize > 0 {
		size = " " + paint(cDim, shortBytes(bundleSize))
	}
	elapsed := paint(cDim, fmt.Sprintf("%.1fs", time.Since(p.started).Seconds()))
	line := fmt.Sprintf("  %s %s %s%s %s", name, paint(cDim, "("+manifestType(string(typ))+")"), statusLabel(status), size, elapsed)
	p.done++
	if i, ok := p.index[key]; ok && p.tty {
		p.rows[i].done = true
		up := len(p.rows) - i
		fmt.Fprintf(p.out, "\x1b[%dA\x1b[2K%s\x1b[%dB\x1b[G", up, line, up)
		if p.done == len(p.rows) {
			p.finish()
		}
		return
	}
	fmt.Fprintf(p.out, "  %s%s\n", paint(cDim, fmt.Sprintf("[%d/%d]", p.done, len(p.rows))), strings.TrimPrefix(line, " "))
}

// finish stops the spinner; safe to call twice.
func (p *progress) finish() {
	select {
	case <-p.stop:
	default:
		close(p.stop)
	}
}
