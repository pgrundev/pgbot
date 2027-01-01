package render

import (
	"fmt"
	"strings"

	"github.com/pgrundev/pgbot/internal/model"
)

// renderFix prints the statements unwrapped, so that they can be copied.
func renderFix(b *strings.Builder, st styler, fix *model.Fix, width int) {
	if fix == nil {
		return
	}
	fmt.Fprintf(b, "     %s\n", st.dim("sql for review, "+fix.Risk+" risk; pgbot does not run it:"))
	sql := strings.Split(fix.SQL, "\n")
	for _, s := range sql[:min(len(sql), evidenceDisplayCap)] {
		fmt.Fprintf(b, "       %s\n", s)
	}
	if more := len(sql) - evidenceDisplayCap; more > 0 {
		fmt.Fprintf(b, "       %s\n", st.dim(fmt.Sprintf("… +%d more in --json", more)))
	}
	for _, note := range fix.Notes {
		for i, line := range wrapText(note, width-9) {
			prefix := "· "
			if i > 0 {
				prefix = "  "
			}
			fmt.Fprintf(b, "       %s\n", st.dim(prefix+line))
		}
	}
}
