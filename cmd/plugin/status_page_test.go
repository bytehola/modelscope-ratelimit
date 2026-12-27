package main

import (
	"strings"
	"testing"
)

func TestStatusPageSchedulePresentation(t *testing.T) {
	page := string(statusPageHTML)
	required := []string{
		`var SCHED_ORDER = ["unauthorized", "unverified", "risky_email", "temporary_limited", "blacklisted", "exhausted", "normal"];`,
		`risky_email: ["b-frozen", "邮箱风险"]`,
		`blacklisted: ["b-glob", "永久黑名单"]`,
		`a.scheduleReportedUntil + " 解除"`,
	}
	for _, marker := range required {
		if !strings.Contains(page, marker) {
			t.Fatalf("status page is missing required schedule presentation marker: %s", marker)
		}
	}
}
