package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// StrataPlacement is observed placement at engine startup, not the profile's
// memory budget. Control's host_experts includes experts left on SSD.
type StrataPlacement struct {
	VRAMExperts         *int `json:"vramExperts,omitempty"`
	NonVRAMExperts      *int `json:"nonVramExperts,omitempty"`
	PinnedRAMExperts    *int `json:"pinnedRamExperts,omitempty"`
	SSDExperts          *int `json:"ssdExperts,omitempty"`
	EffectiveReserveMib *int `json:"effectiveReserveMib,omitempty"`
}

// withStrataPlacementLog preserves the serving plan if optional capture fails.
func withStrataPlacementLog(dir string, rendered []byte) ([]byte, *os.File) {
	path := filepath.Join(dir, "engine.log")
	var config map[string]json.RawMessage
	if err := json.Unmarshal(rendered, &config); err != nil || config == nil {
		return rendered, nil
	}
	config["log"], _ = json.Marshal(path)
	configured, err := json.Marshal(config)
	if err != nil {
		return rendered, nil
	}
	// Create exclusively and retain the descriptor for this Control launch.
	// Readers never reopen the path, even if it is replaced by a FIFO or link.
	capture, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return rendered, nil
	}
	return configured, capture
}

type strataPlacementObservation struct {
	capture *os.File
	file    os.FileInfo
	scan    strataPlacementScan
}

type strataPlacementScan struct {
	reserve, ssd *int
}

func sameStrataPlacementLog(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Snapshot the log before any readiness probes. A log write during probing
// can be a new engine attempt, so never combine those samples in one report.
func strataPlacementLogInfo(capture *os.File) os.FileInfo {
	if capture == nil {
		return nil
	}
	info, err := capture.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	current, err := os.Lstat(capture.Name())
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) {
		return nil
	}
	return current
}

func (o *strataPlacementObservation) apply(before os.FileInfo, generation *int, p *StrataPlacement) {
	if generation == nil || *generation != 1 || !sameStrataPlacementLog(before, strataPlacementLogInfo(o.capture)) {
		return
	}
	if !sameStrataPlacementLog(o.file, before) {
		scan, ok := readStrataPlacementLog(o.capture)
		if !ok || !sameStrataPlacementLog(before, strataPlacementLogInfo(o.capture)) {
			return
		}
		o.file, o.scan = before, scan
	}
	p.EffectiveReserveMib = o.scan.reserve
	if ssd := o.scan.ssd; ssd != nil {
		if p.NonVRAMExperts == nil {
			p.SSDExperts = ssd
		} else if *ssd <= *p.NonVRAMExperts {
			p.SSDExperts = ssd
			pinned := *p.NonVRAMExperts - *ssd
			p.PinnedRAMExperts = &pinned
		}
	}
}

func strataPlacementNumber(raw string) *int {
	n, err := strconv.ParseUint(raw, 10, 31)
	if err != nil {
		return nil
	}
	value := int(n)
	return &value
}

var (
	strataEngineStart = regexp.MustCompile(`^\[strata\] \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} engine started: `)
	strataSSDLine = regexp.MustCompile(`^q4lite tier: (\d+) experts \([\d.]+ %\) stay in the model file \(RAM budget \d+ MiB\): read through a pinned ring of \d+ slots when a layer selects them$`)
	strataNoSSDLine = regexp.MustCompile(`^q4lite tier: every expert is in VRAM or pinned RAM, nothing is read from the drive \(RAM budget \d+ MiB\)$`)
	strataReserveLine = regexp.MustCompile(`^q4lite tier: \d+ of \d+ MiB of experts on the card \([\d.]+ % of the experts\), the rest in pinned RAM; floor (\d+) MiB, [\d.]+ s$`)
)

// A fresh private log must fit in the read budget and contain exactly one
// attempt. Control emits a start marker for each spawn, but only increments
// the metrics generation at READY; after retries the two cannot be joined.
func readStrataPlacementLog(capture *os.File) (strataPlacementScan, bool) {
	var scan strataPlacementScan
	b, whole, ok := readStrataLogTail(capture, 128<<10)
	if !ok || !whole {
		return scan, ok
	}
	text := string(b)
	if !strings.HasSuffix(text, "\n") {
		return scan, true // A partial line could be the next attempt's marker.
	}
	var started, noSSD, ssdConflict, reserveConflict bool
	observe := func(value **int, conflict *bool, raw string) {
		if *conflict {
			return
		}
		n := strataPlacementNumber(raw)
		if n == nil || (*value != nil && **value != *n) {
			*value, *conflict = nil, true
			return
		}
		*value = n
	}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		switch {
		case strataEngineStart.MatchString(line):
			if started {
				return strataPlacementScan{}, true
			}
			started = true
		case !started:
			continue
		case strataNoSSDLine.MatchString(line):
			noSSD = true
		default:
			if match := strataSSDLine.FindStringSubmatch(line); match != nil {
				observe(&scan.ssd, &ssdConflict, match[1])
			}
			if match := strataReserveLine.FindStringSubmatch(line); match != nil {
				observe(&scan.reserve, &reserveConflict, match[1])
			}
		}
	}
	// Some builds also print the generic no-drive line after the SSD line.
	if scan.ssd == nil && !ssdConflict && noSSD {
		scan.ssd = strataPlacementNumber("0")
	}
	return scan, true
}

func readStrataLogTail(capture *os.File, limit int64) (data []byte, whole, ok bool) {
	before := strataPlacementLogInfo(capture)
	if before == nil {
		return nil, false, false
	}
	offset := max(int64(0), before.Size()-limit)
	n := before.Size()-offset
	data, err := io.ReadAll(io.NewSectionReader(capture, offset, n))
	if err != nil || int64(len(data)) != n || !sameStrataPlacementLog(before, strataPlacementLogInfo(capture)) {
		return nil, false, false
	}
	return data, offset == 0, true
}

// Keep the journal excerpt bounded and escaped. The writer must be the local
// service log, never a heartbeat error sink.
func logStrataTimeout(w io.Writer, capture *os.File) {
	if tail, _, ok := readStrataLogTail(capture, 4096); ok && len(tail) != 0 {
		fmt.Fprintf(w, "Strata native readiness timeout, engine log tail: %q\n", tail)
	}
}
