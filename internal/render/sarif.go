package render

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/owenrumney/go-sarif/v2/sarif"
	"github.com/pgrundev/pgbot/internal/model"
)

// docsBaseURL is where a finding's catalogue page lives, used as the SARIF
// helpUri so GitHub's Security tab links each result to its explanation.
const docsBaseURL = "https://github.com/pgrundev/pgbot/blob/main/docs/findings/"

// DefaultSARIFFile is where alerts point when no file is named. GitHub requires a
// file and a region, and a database has neither. The configuration file is where a
// finding is tuned or suppressed. It never depends on what exists, because another
// path makes another alert.
const DefaultSARIFFile = ".pgbot.toml"

// SARIFFileURI turns a path below the repository root into the relative URI that
// GitHub matches with a committed file.
func SARIFFileURI(file string) (string, error) {
	p := path.Clean(strings.ReplaceAll(file, `\`, "/"))
	if file == "" || p == "." || path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") || strings.Contains(p, ":") {
		return "", fmt.Errorf("%q is not a file path relative to the repository root", file)
	}
	return (&url.URL{Path: p}).EscapedPath(), nil
}

// SARIF writes the findings as SARIF 2.1.0 — the format GitHub's code-scanning
// upload turns into Security-tab alerts. The catalogue built in B7 is exactly the
// metadata SARIF wants: finding id → ruleId, severity → level, the docs page →
// helpUri, and the finding's Object → a logical location. Suppressed findings are
// emitted with a SARIF `suppressions` entry, not dropped, so a reviewer sees what
// a config muted. Built with go-sarif so the output is valid by construction.
//
// file is the repository file the alerts point to ("" = DefaultSARIFFile).
func SARIF(w io.Writer, c *model.Context, file string) error {
	uri, err := SARIFFileURI(strOr(file, DefaultSARIFFile))
	if err != nil {
		return err
	}
	report, err := sarif.New(sarif.Version210)
	if err != nil {
		return err
	}
	run := sarif.NewRunWithInformationURI("pgbot", "https://pgbot.dev")

	seenRule := map[string]bool{}
	for i := range c.Findings {
		f := &c.Findings[i]
		// --fail-on-new (D3-2): a finding already in the base isn't a regression
		// this change introduced. Excluded from SARIF so the Security tab annotates
		// only what the PR added (it stays in --json). Suppressed criticals still
		// surface via their suppression below.
		if f.Preexisting {
			continue
		}
		if !seenRule[f.ID] {
			seenRule[f.ID] = true
			rule := run.AddRule(f.ID).
				WithHelpURI(docsBaseURL + f.ID + ".md").
				WithDescription(headline(f))
			rule.WithProperties(sarif.Properties{
				"dimension":         f.Impact.Dimension,
				"defaultSeverity":   f.Severity,
				"security-severity": securityScore(f),
			})
		}

		result := run.CreateResultForRule(f.ID).
			WithLevel(sarifLevel(f.Severity)).
			WithMessage(sarif.NewTextMessage(resultMessage(f)))

		// GitHub matches alerts of two runs by this value and the rule. It holds no
		// location or text, so an alert stays the same when an aggregate finding
		// gains or loses an object.
		id := sha256.Sum256([]byte(f.ID + "\x00" + f.Object))
		result.WithPartialFingerPrints(map[string]any{"primaryLocationLineHash": hex.EncodeToString(id[:8]) + ":1"})

		// A database object isn't a source file: the logical location names it, the
		// physical one is there because GitHub requires it.
		objs := namedObjects(f)
		if len(objs) == 0 {
			objs = []string{strOr(f.Object, "cluster")}
		}
		var where []*sarif.LogicalLocation
		for _, o := range objs[:min(len(objs), objectNamesCap)] {
			where = append(where, sarif.NewLogicalLocation().WithFullyQualifiedName(o).WithKind("resource"))
		}
		result.AddLocation(sarif.NewLocation().WithLogicalLocations(where).WithPhysicalLocation(
			sarif.NewPhysicalLocation().WithArtifactLocation(sarif.NewSimpleArtifactLocation(uri)).
				WithRegion(sarif.NewRegion().WithStartLine(1).WithStartColumn(1).WithEndLine(1).WithEndColumn(2))))

		if f.Suppressed {
			result.WithSuppression([]*sarif.Suppression{
				sarif.NewSuppression("external").
					WithJustifcation(strOr(f.SuppressionReason, "suppressed by .pgbot.toml")),
			})
		}
	}

	report.AddRun(run)
	var b bytes.Buffer
	if err := report.PrettyWrite(&b); err != nil {
		return err
	}
	_, err = w.Write(reNullMember.ReplaceAll(b.Bytes(), nil))
	return err
}

// reNullMember matches the unset members of a suppression, which the library
// writes as null although SARIF allows none. Each stands on a line of its own.
var reNullMember = regexp.MustCompile(`(?m)^ *"(?:status|location|guid)": null,\n`)

// sarifLevel maps pgbot severities to SARIF result levels.
func sarifLevel(sev string) string {
	switch sev {
	case model.SeverityCritical:
		return "error"
	case model.SeverityWarn:
		return "warning"
	default:
		return "note"
	}
}

// securityScore gives GitHub a 0–10 severity it sorts by (critical=9, warn=5.5,
// info=2), from the finding's Impact where present.
func securityScore(f *model.Finding) string {
	switch f.Severity {
	case model.SeverityCritical:
		return "9.0"
	case model.SeverityWarn:
		return "5.5"
	default:
		return "2.0"
	}
}

// resultMessage is the per-result text: the title, the objects, the remediation, and — for a
// destructive-action finding — its structured safety guards, so a DROP INDEX /
// VACUUM FULL warning is never lost on the way to the GitHub Security tab.
func resultMessage(f *model.Finding) string {
	msg := headline(f)
	if names := objectNames(f); names != "" {
		msg += ": " + names
	}
	if f.Remediation != "" {
		msg += " — " + remediation(f)
	}
	if s := safetyText(f); s != "" {
		msg += " " + s
	}
	return msg
}

func strOr(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}
