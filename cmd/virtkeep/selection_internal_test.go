package main

import (
	"encoding/json/v2"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRecoveryTimes(t *testing.T) {
	t.Parallel()

	zone, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, time.March, 30, 1, 15, 0, 0, zone)
	for _, test := range []struct {
		input string
		want  string
	}{
		{yesterday, "2026-03-29T23:59:59.999999999+02:00"},
		{"2026-03-29", "2026-03-29T23:59:59.999999999+02:00"},
		{"12h", "2026-03-29T13:15:00+02:00"},
		{"2d", "2026-03-28T01:15:00+01:00"},
		{"1w", "2026-03-23T01:15:00+01:00"},
		{"2026-03-28 18:30", "2026-03-28T18:30:00+01:00"},
		{"2026-03-28 18:30:01", "2026-03-28T18:30:01+01:00"},
		{"2026-03-29 03:00:00.125", "2026-03-29T03:00:00.125+02:00"},
		{"2026-03-29T02:30:00+01:00", "2026-03-29T02:30:00+01:00"},
	} {
		got, parseErr := parseMoment(test.input, now, true)
		if parseErr != nil || got.Format(time.RFC3339Nano) != test.want {
			t.Errorf("%s = %s, %v", test.input, got, parseErr)
		}
	}

	for _, input := range []string{"", "0h", "-1w", "2m", "999999999999999999999d", "2026-02-29"} {
		_, err = parseMoment(input, now, true)
		if !errors.Is(err, errMoment) {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestMissingLocalTime(t *testing.T) {
	t.Parallel()

	zone, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, time.March, 30, 2, 30, 0, 0, zone)
	for input, reference := range map[string]time.Time{
		"2026-03-29 02:30":    now,
		"2026-03-29 02:30:45": now,
		"1d":                  now,
		"1w":                  now.AddDate(0, 0, 6),
	} {
		got, parseErr := timeOption("-at", input, reference, true)
		if !errors.Is(parseErr, errUsage) || !errors.Is(parseErr, errMoment) {
			t.Errorf("%s = %s, %v, want invalid local time", input, got, parseErr)
		}
	}

	got, err := parseMoment("24h", now, true)
	if err != nil || got.Format(time.RFC3339) != "2026-03-29T01:30:00+01:00" {
		t.Errorf("24h = %s, %v", got, err)
	}
}

func TestLocalDayBoundaries(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		zone, date, start, end string
	}{
		{"America/Sao_Paulo", "2018-11-03", "2018-11-03T00:00:00-03:00", "2018-11-03T23:59:59.999999999-03:00"},
		{"America/Sao_Paulo", "2018-11-04", "2018-11-04T01:00:00-02:00", "2018-11-04T23:59:59.999999999-02:00"},
		{"Asia/Amman", "1995-09-15", "1995-09-15T00:00:00+03:00", "1995-09-15T23:59:59.999999999+02:00"},
		{"Asia/Amman", "2021-03-26", "2021-03-26T01:00:00+03:00", "2021-03-26T23:59:59.999999999+03:00"},
		{"Pacific/Apia", "2011-12-29", "2011-12-29T00:00:00-10:00", "2011-12-29T23:59:59.999999999-10:00"},
	} {
		zone, err := time.LoadLocation(test.zone)
		if err != nil {
			t.Fatal(err)
		}

		now := time.Unix(0, 0).In(zone)

		start, err := parseMoment(test.date, now, false)
		if err != nil || start.Format(time.RFC3339Nano) != test.start {
			t.Errorf("start of %s in %s = %s, %v", test.date, zone, start, err)
		}

		end, err := parseMoment(test.date, now, true)
		if err != nil || end.Format(time.RFC3339Nano) != test.end {
			t.Errorf("end of %s in %s = %s, %v", test.date, zone, end, err)
		}
	}
}

func TestSkippedDate(t *testing.T) {
	t.Parallel()

	zone, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2011, time.December, 31, 12, 0, 0, 0, zone)
	for _, input := range []string{"2011-12-30", yesterday} {
		got, parseErr := parseMoment(input, now, true)
		if !errors.Is(parseErr, errMoment) {
			t.Errorf("%s = %s, %v, want invalid date", input, got, parseErr)
		}
	}
}

func TestRestoreSelection(t *testing.T) {
	t.Parallel()

	const (
		latestFlag  = "-latest"
		salvageFlag = "-allow-incomplete"
		brokenID    = "cccccccc"
		atFlag      = "-at"
		oldID       = "aaaaaaaa11111111"
		nextID      = "bbbbbbbb"
	)

	list := strings.NewReplacer("s1", oldID, "s2", nextID, "s3", brokenID).Replace(snapshotList)
	list = strings.Replace(list, "run=r3\",\"files=2", "run=r3\",\"files=3", 1)
	file := configure(t, "{}")
	program := fakeProgram(t, "echo '"+list+"'")

	for _, test := range []struct {
		machine string
		want    string
		flags   []string
	}{
		{webName, nextID, []string{latestFlag}},
		{"site", nextID, []string{atFlag, latest}},
		{"u1", oldID, []string{atFlag, "2026-01-01T00:00:00Z"}},
		{webName, "", []string{atFlag, "2025-12-31T23:59:59Z"}},
		{oldID, "", []string{latestFlag}},
		{webName, "", []string{atFlag, "2w", latestFlag}},
		{oldID, oldID, nil},
		{brokenID, "", nil},
		{brokenID, brokenID, []string{salvageFlag}},
		{brokenID, "", []string{salvageFlag, latestFlag}},
		{brokenID, "", []string{salvageFlag, atFlag, yesterday}},
		{webName, "", []string{salvageFlag}},
		{oldID[:8], oldID, nil},
	} {
		values := newSettings(restoreCommandName, io.Discard)
		choice := values.addSelection()

		args := append([]string{configOption, file, resticOption, program}, test.flags...)

		err := values.parse(append(args, test.machine, "out"))
		if err != nil {
			t.Fatal(err)
		}

		before, err := choice.cutoff()
		got := ""

		if err == nil {
			point, pointErr := values.recoveryPoint(t.Context(), before, choice)
			got, err = point.Snapshot, pointErr
		}

		if got != test.want || (err != nil) != (test.want == "") {
			t.Errorf("%s %q = %q, %v", test.machine, test.flags, got, err)
		}
	}
}

const (
	jsonOption    = "-json"
	machineField  = "machine"
	snapshotField = "snapshot"
)

func TestAssistantRejectsMixedSelectors(t *testing.T) {
	t.Parallel()
	session := connectAssistant(t, "{}", "exit 1", true)

	for _, args := range []map[string]any{
		{machineField: webName},
		{machineField: webName, latest: true, "allow_incomplete": true},
		{snapshotField: "aabbccdd", latest: true},
		{machineField: webName, snapshotField: "aabbccdd", "at": yesterday},
		{machineField: webName, latest: true, "at": "1d"},
	} {
		args["destination"] = "new"

		reply, failed := ask(t, session, restoreCommandName, args)
		if !failed || !strings.Contains(reply, latest) {
			t.Errorf("restore %v: %s", args, reply)
		}
	}
}

func TestHistoryFilters(t *testing.T) {
	t.Parallel()

	const (
		from = "2026-01-02T00:00:00Z"
		end  = "2026-01-03T00:00:00Z"
	)

	script := "echo '" + snapshotList + "'"
	session := assistant(t, script)

	text, failed := ask(
		t,
		session,
		toolSnapshots,
		map[string]any{fromField: from, "to": end, latest: true, limitField: 1},
	)
	if failed || !strings.Contains(text, `"total":2`) || !strings.Contains(text, `"snapshot":"s3"`) ||
		strings.Contains(text, `"snapshot":"s2"`) || !strings.Contains(text, `"result":"ok"`) {
		t.Errorf("filtered snapshots: %s", text)
	}

	text, failed = ask(t, session, toolSnapshots, map[string]string{fromField: end, "to": from})
	if !failed || !strings.Contains(text, "-from") {
		t.Errorf("reversed range: %s", text)
	}

	file := configure(t, "{}")
	cmd := []string{snapshotsName, configOption, file, resticOption, fakeProgram(t, script)}
	testRuns(t, []runCase{
		{
			name:      "end included",
			arguments: append(cmd, "-to", from, "-latest", webName),
			stdout:    "s2",
			stderr:    "",
			code:      0,
		},
		{name: "bad start", arguments: append(cmd, "-from", "bad"), stdout: "", stderr: "-from", code: exitUsage},
		{name: "bad end", arguments: append(cmd, "-to", "bad"), stdout: "", stderr: "-to", code: exitUsage},
	})
}

func TestHistoryByResult(t *testing.T) {
	t.Parallel()

	broken := strings.Replace(snapshotList, `run=r2","files=2`, `run=r2","files=3`, 1)

	session := assistant(t, "echo '"+broken+"'")
	for flag, want := range map[string]string{"only_valid": "s1", "only_errors": "s2"} {
		text, failed := ask(
			t,
			session,
			toolSnapshots,
			map[string]any{flag: true, latest: true, machinesKey: []string{webName}},
		)
		if failed || !strings.Contains(text, want) || !strings.Contains(text, `"total":1`) {
			t.Errorf("%s: %s", flag, text)
		}
	}

	_, failed := ask(t, session, toolSnapshots, map[string]bool{"only_valid": true, "only_errors": true})
	if !failed {
		t.Error("accepted incompatible filters")
	}
}

const storedID = "12345678"

// storedBackup has a backup of web that was stored with a number of files, and now has two.
func storedBackup(t *testing.T, stored int, tags string) string {
	t.Helper()

	return fakeProgram(t, storedBackupScript(stored, tags))
}

func storedBackupScript(stored int, tags string) string {
	return `case "$*" in
*snapshots*) echo '[{"id":"` + storedID + `","time":"2026-01-02T00:00:00Z",
"tags":["vm=12345678-1000-4000-8000-0123456789ab","name=web","run=12345678-2000-4000-8000-0123456789ab",` + tags + `],
"summary":{"total_files_processed":` + strconv.Itoa(stored) + `}}]' ;;
*check*|*unlock*) ;;
*dump*) echo '{"version":2,"domain_uuid":"12345678-1000-4000-8000-0123456789ab",
"run":"12345678-2000-4000-8000-0123456789ab","disks":[{"name":"vda","size":0,"region_size":1}]}' ;;
*ls*) echo '{"type":"file","path":"/meta/manifest.json","size":100}
{"type":"file","path":"/meta/domain.xml","size":12}' ;;
*) exit 1 ;;
esac`
}

func TestInspectIdentity(t *testing.T) {
	t.Parallel()

	file := configure(t, "{}")
	original := storedBackupScript(2, `"files=2"`)

	for _, test := range []struct {
		want  error
		field string
		value string
	}{
		{errIdentity, "vm=12345678", "vm=87654321"},
		{errIdentity, "run=12345678", "run=87654321"},
		{errReferenceID, storedID, storedID + "invalid"},
	} {
		script := strings.Replace(original, test.field, test.value, 1)
		program := fakeProgram(t, script)
		session := assistant(t, script)

		for _, diagnose := range []bool{false, true} {
			args := []string{configOption, file, resticOption, program, jsonOption}
			if diagnose {
				args = append(args, "-allow-incomplete")
			}

			var output strings.Builder

			err := inspectCommand(t.Context(), append(args, storedID), &output, io.Discard)
			if !errors.Is(err, test.want) || output.Len() != 0 {
				t.Errorf("inspect %s, diagnose %t: output %q, error %v", test.field, diagnose, &output, err)
			}

			text, failed := ask(t, session, toolInspect, map[string]any{
				snapshotField: storedID, "allow_incomplete": diagnose,
			})
			if !failed || !strings.Contains(text, test.want.Error()) {
				t.Errorf("MCP %s, diagnose %t: %s", test.field, diagnose, text)
			}
		}
	}
}

func TestInspectUnknownCount(t *testing.T) {
	t.Parallel()

	const unknownResult = "unknown"

	file, program := configure(t, "{}"), storedBackup(t, 2, `"virtkeep"`)
	args := []string{inspectName, configOption, file, resticOption, program, jsonOption, "-allow-incomplete", storedID}

	var output strings.Builder

	code := run(t.Context(), args, &output, &output)

	var detail snapshotDetail

	err := json.Unmarshal([]byte(output.String()), &detail)
	if code != 0 || err != nil || detail.Result != unknownResult || detail.Diagnosis == nil ||
		detail.Diagnosis.Problem != errUnknownCount.Error() || strings.Contains(output.String(), `"expected_files"`) {
		t.Errorf("unknown count: %s", output.String())
	}
}
