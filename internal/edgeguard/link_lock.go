package edgeguard

import (
	"fmt"
	"slices"
	"strings"
)

// Link states of a wired port. linkWireless stands for a Wi-Fi interface, where a link
// means a connection to a network and not a cable, so it is not locked.
const (
	linkUp       = "1"
	linkDown     = "0"
	linkUnknown  = "unknown"
	linkWireless = "wireless"
)

// randomMAC stands for the address of a card that gets a new one at each start.
const randomMAC = "random"

// brokenLinkLocks returns the ports that had no carrier in the baseline and have one now.
func brokenLinkLocks(locked, live []NICIdentity) []NICIdentity {
	liveByKey := indexNICs(live)
	broken := make([]NICIdentity, 0)
	keys := nicKeys(locked)
	for i, lock := range locked {
		current, ok := liveByKey[keys[i]]
		if !ok {
			continue
		}
		state := normalizeLinkState(lock.LinkState)
		if (state == linkDown || state == linkUnknown) && normalizeLinkState(current.LinkState) == linkUp {
			broken = append(broken, current)
		}
	}
	return broken
}

// keepLinksUp returns the live ports. A port that had a link before counts as up.
func keepLinksUp(before, live []NICIdentity) []NICIdentity {
	earlier := indexNICs(before)
	out := slices.Clone(live)
	keys := nicKeys(live)
	for i := range out {
		if earlier[keys[i]].LinkState == linkUp {
			out[i].LinkState = linkUp
		}
	}
	return out
}

type downwardNotice struct {
	message string
}

// applyDownwardObservations returns a log line for each locked-up NIC whose
// live carrier moved to 0 or unknown since the previous observation. The
// returned map is the observation state for the next check. Recovery to 1
// clears that NIC so a later drop is logged again.
func applyDownwardObservations(previous map[string]string, locked, live []NICIdentity) ([]downwardNotice, map[string]string) {
	next := make(map[string]string, len(previous))
	for key, state := range previous {
		next[key] = state
	}
	liveByKey := indexNICs(live)
	notices := make([]downwardNotice, 0)
	keys := nicKeys(locked)
	for i, lock := range locked {
		if normalizeLinkState(lock.LinkState) != linkUp {
			continue
		}
		key := keys[i]
		current, ok := liveByKey[key]
		if !ok {
			delete(next, key)
			continue
		}
		liveState := normalizeLinkState(current.LinkState)
		if liveState == linkUp {
			delete(next, key)
			continue
		}
		if liveState != linkDown && liveState != linkUnknown {
			continue
		}
		if previous[key] == liveState {
			continue
		}
		notices = append(notices, downwardNotice{
			message: fmt.Sprintf(
				"NIC %s (%s) link state 1 -> %s; node stays provisioned",
				lock.Name, lock.MAC, liveState,
			),
		})
		next[key] = liveState
	}
	return notices, next
}

func indexNICs(nics []NICIdentity) map[string]NICIdentity {
	keys := nicKeys(nics)
	indexed := make(map[string]NICIdentity, len(nics))
	for i, nic := range nics {
		indexed[keys[i]] = nic
	}
	return indexed
}

// nicKeys returns a key for each card: the address, with the name when several cards have
// the same one.
func nicKeys(nics []NICIdentity) []string {
	count := make(map[string]int, len(nics))
	for _, nic := range nics {
		count[normalizeString(nic.MAC)]++
	}
	keys := make([]string, len(nics))
	for i, nic := range nics {
		keys[i] = normalizeString(nic.MAC)
		if count[keys[i]] > 1 || keys[i] == randomMAC {
			keys[i] += "|" + normalizeString(nic.Name)
		}
	}
	return keys
}

func normalizeLinkState(state string) string {
	state = strings.ToLower(strings.TrimSpace(state))
	if state == "" {
		return linkUnknown
	}
	return state
}
