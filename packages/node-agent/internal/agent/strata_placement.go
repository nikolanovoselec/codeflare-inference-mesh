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
func withStrataPlacementLog(dir string, rendered []byte) ([]byte, string) {
	path := filepath.Join(dir, "engine.log")
	if err := writeStrataPrivateFile(path, nil); err != nil {
		return rendered, ""
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal(rendered, &config); err != nil || config == nil {
		return rendered, ""
	}
	config["log"], _ = json.Marshal(path)
	configured, err := json.Marshal(config)
	if err != nil {
		return rendered, ""
	}
	return configured, path
}

type strataPlacementObservation struct {
	file os.FileInfo
	scan strataPlacementScan
}

type strataPlacementScan struct {
	reserve, ssd *int
}

func sameStrataPlacementLog(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Snapshot the log before any readiness probes. A log write during probing
// can be a new engine attempt, so never combine those samples in one report.
func strataPlacementLogInfo(path string) os.FileInfo {
	if path == "" {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

func (o *strataPlacementObservation) apply(path string, before os.FileInfo, generation *int, p *StrataPlacement) {
	if generation == nil || *generation != 1 || !sameStrataPlacementLog(before, strataPlacementLogInfo(path)) {
		return
	}
	if !sameStrataPlacementLog(o.file, before) {
		scan, ok := readStrataPlacementLog(path)
		if !ok || !sameStrataPlacementLog(before, strataPlacementLogInfo(path)) {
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
func readStrataPlacementLog(path string) (strataPlacementScan, bool) {
	var scan strataPlacementScan
	b, whole, ok := readStrataLogTail(path, 128<<10)
	if !ok || !whole {
		return scan, ok
	}
	text := string(b)
	if !strings.HasSuffix(text, "\n") {
		return scan, true // A partial line could be the next attempt's marker.
	}
	var started, noSSD bool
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
				scan.ssd = strataPlacementNumber(match[1])
			}
			if match := strataReserveLine.FindStringSubmatch(line); match != nil {
				scan.reserve = strataPlacementNumber(match[1])
			}
		}
	}
	// Some builds also print the generic no-drive line after the SSD line.
	if scan.ssd == nil && noSSD {
		scan.ssd = strataPlacementNumber("0")
	}
	return scan, true
}

func readStrataLogTail(path string, limit int64) (data []byte, whole, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, false
	}
	offset := max(int64(0), info.Size()-limit)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, false, false
	}
	n := info.Size()-offset
	data, err = io.ReadAll(io.LimitReader(f, n))
	return data, offset == 0, err == nil && int64(len(data)) == n
}

// Keep the journal excerpt bounded and escaped. The writer must be the local
// service log, never a heartbeat error sink.
func logStrataTimeout(w io.Writer, path string) {
	if tail, _, ok := readStrataLogTail(path, 4096); ok && len(tail) != 0 {
		fmt.Fprintf(w, "Strata native readiness timeout, engine log tail: %q\n", tail)
	}
}
