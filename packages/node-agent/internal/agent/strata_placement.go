package agent

import (
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// StrataPlacement is observed placement at engine startup, not the profile's
// memory budget. Control's host_experts includes experts left on SSD.
type StrataPlacement struct {
	VRAMExperts         int  `json:"vramExperts"`
	NonVRAMExperts      int  `json:"nonVramExperts"`
	PinnedRAMExperts    *int `json:"pinnedRamExperts,omitempty"`
	SSDExperts          *int `json:"ssdExperts,omitempty"`
	EffectiveReserveMib *int `json:"effectiveReserveMib,omitempty"`
}

// Decode the optional engine fields independently of readiness: an unknown
// metrics format must not prevent a verified model from serving.
func observedStrataPlacement(vram, host []byte) *StrataPlacement {
	v := strataPlacementNumber(string(vram))
	h := strataPlacementNumber(string(host))
	if v == nil || h == nil {
		return nil
	}
	return &StrataPlacement{VRAMExperts: *v, NonVRAMExperts: *h}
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
func readStrataPlacementLog(path string, placement *StrataPlacement) {
	const limit = 128 << 10
	f, err := os.Open(path)
	if err != nil { return }
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() { return }
	offset := max(int64(0), info.Size()-limit)
	if _, err := f.Seek(offset, io.SeekStart); err != nil { return }
	b, err := io.ReadAll(io.LimitReader(f, info.Size()-offset))
	if err != nil { return }
	text := string(b)
	if offset != 0 {
		_, rest, found := strings.Cut(text, "\n")
		if !found { return }
		text = rest
	}
	end := strings.LastIndexByte(text, '\n')
	if end < 0 { return }
	var started, noSSD bool
	var ssd, reserve *int
	for _, raw := range strings.Split(text[:end], "\n") {
		line := strings.TrimSuffix(raw, "\r")
		switch {
		case strataEngineStart.MatchString(line):
			started, noSSD, ssd, reserve = true, false, nil, nil
		case !started:
			continue
		case strataNoSSDLine.MatchString(line):
			noSSD = true
		default:
			if match := strataSSDLine.FindStringSubmatch(line); match != nil {
				ssd = strataPlacementNumber(match[1])
			}
			if match := strataReserveLine.FindStringSubmatch(line); match != nil {
				reserve = strataPlacementNumber(match[1])
			}
		}
	}
	placement.EffectiveReserveMib = reserve
	// Some builds print the generic no-drive line even after the explicit SSD
	// staging line. The precise expert count takes precedence.
	if ssd == nil && noSSD { ssd = strataPlacementNumber("0") }
	if ssd != nil && *ssd <= placement.NonVRAMExperts {
		pinned := placement.NonVRAMExperts - *ssd
		placement.SSDExperts, placement.PinnedRAMExperts = ssd, &pinned
	}
}
