package agent

import (
	"encoding/json"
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
	file       os.FileInfo
	scan       strataPlacementScan
	boundFile  os.FileInfo
	generation int
	start      int64
}

type strataPlacementScan struct {
	start        int64 // byte offset of the last complete start marker; -1 if absent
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
	if generation == nil || *generation < 1 || !sameStrataPlacementLog(before, strataPlacementLogInfo(path)) {
		return
	}
	if !sameStrataPlacementLog(o.file, before) {
		scan, ok := readStrataPlacementLog(path)
		if !ok || !sameStrataPlacementLog(before, strataPlacementLogInfo(path)) {
			return
		}
		o.file, o.scan = before, scan
	}
	if o.scan.start < 0 {
		return
	}
	// Control appends a marker before each spawn and increments gen at READY.
	// Require a newer marker and the next generation together. Either order
	// can be observed first; in that window only the metrics counts are safe.
	if o.boundFile == nil {
		if *generation != 1 {
			return
		}
		o.boundFile, o.generation, o.start = before, *generation, o.scan.start
	} else if !os.SameFile(o.boundFile, before) {
		return
	} else if *generation == o.generation+1 && o.scan.start > o.start {
		o.generation, o.start = *generation, o.scan.start
	}
	if *generation != o.generation || o.scan.start != o.start {
		return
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

// Only use complete lines from the most recent start in this private Control
// log. Earlier engine attempts can coexist in it (including Control retries).
func readStrataPlacementLog(path string) (strataPlacementScan, bool) {
	scan := strataPlacementScan{start: -1}
	const limit = 128 << 10
	f, err := os.Open(path)
	if err != nil {
		return scan, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return scan, false
	}
	offset := max(int64(0), info.Size()-limit)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return scan, false
	}
	b, err := io.ReadAll(io.LimitReader(f, info.Size()-offset))
	if err != nil || int64(len(b)) != info.Size()-offset {
		return scan, false
	}
	text := string(b)
	if offset != 0 {
		_, rest, found := strings.Cut(text, "\n")
		if !found {
			return scan, true
		}
		offset += int64(len(text)-len(rest))
		text = rest
	}
	end := strings.LastIndexByte(text, '\n')
	if end < 0 {
		return scan, true
	}
	var noSSD bool
	for _, raw := range strings.Split(text[:end], "\n") {
		line := strings.TrimSuffix(raw, "\r")
		position := offset
		offset += int64(len(raw)+1)
		switch {
		case strataEngineStart.MatchString(line):
			scan = strataPlacementScan{start: position}
			noSSD = false
		case scan.start < 0:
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
	// Some builds print the generic no-drive line even after the explicit SSD
	// staging line. The precise expert count takes precedence.
	if scan.ssd == nil && noSSD {
		scan.ssd = strataPlacementNumber("0")
	}
	return scan, true
}
