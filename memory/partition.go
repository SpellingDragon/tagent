// Partition namespace resolution of the memory side: each agent reads its own
// namespace first, followed by declared cross-namespace reads in order.
package memory

import "strings"

// PartitionsOf reports the partitions one agent may read across: its own
// namespace first, then every cross-namespace read its memory declaration
// grants, deduplicated in declaration order. The granted set is what the recall
// tools of that agent are built over, so no call can widen it.
func PartitionsOf(id string, extra []string) []string {
	var names []string
	seen := map[string]bool{}
	if own := strings.TrimSpace(id); own != "" {
		names = append(names, own)
		seen[own] = true
	}
	for _, name := range extra {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		names = append(names, trimmed)
	}
	return names
}
