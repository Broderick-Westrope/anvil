package dialog

import (
	"fmt"

	"github.com/charmbracelet/x/ansi"
)

const (
	// bulletListMax is how many items a confirmation lists by name.
	bulletListMax = 3
	// bulletListWidth bounds each listed item's label.
	bulletListWidth = 48
)

// backgroundTaskResumeHint tells the user how background task calls that a
// quit or reload interrupts get picked up again.
const backgroundTaskResumeHint = "Each one's parent gets a notice saying how to resume it."

// bulletList lists items for a confirmation, truncating each one and
// folding those past the first few into a count.
func bulletList(items []string) []string {
	var lines []string
	for i, item := range items {
		if i == bulletListMax {
			lines = append(lines, fmt.Sprintf("+%d more", len(items)-bulletListMax))
			break
		}
		lines = append(lines, "• "+ansi.Truncate(item, bulletListWidth, "…"))
	}
	return lines
}
