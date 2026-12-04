package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSafeFileName(t *testing.T) {
	cases := map[string]string{
		"":                   "arquivo",
		".":                  "arquivo",
		"..":                 "arquivo",
		"../../etc/passwd":   "-..-etc-passwd",
		"..\\..\\win.ini":    "-..-win.ini",
		"C:\\Windows\\x.exe": "C--Windows-x.exe",
		"Cartinha João.jpg":  "Cartinha João.jpg",
		"a\x00b":             "a-b",
		" trailing. ":        "trailing",
	}
	for input, want := range cases {
		if got := safeFileName(input); got != want {
			t.Errorf("safeFileName(%q) = %q, want %q", input, got, want)
		}
		if got := safeFileName(input); strings.ContainsAny(got, "/\\") || got == "." || got == ".." {
			t.Errorf("safeFileName(%q) produced unsafe %q", input, got)
		}
	}
	if got := safeFileName(strings.Repeat("a", 500)); len([]rune(got)) > 150 {
		t.Errorf("expected length cap, got %d", len(got))
	}
}

func TestIsSafeJobID(t *testing.T) {
	for _, id := range []string{"3f2b8c1e-1234-4abc-9def-0123456789ab", "print-1700000000-abc123"} {
		if !isSafeJobID(id) {
			t.Errorf("expected %q to be safe", id)
		}
	}
	for _, id := range []string{"", "..", "a/../b", "../x", "a b", strings.Repeat("a", 200)} {
		if isSafeJobID(id) {
			t.Errorf("expected %q to be rejected", id)
		}
	}
}

func TestUpdateRequiresValidChecksum(t *testing.T) {
	binary := []byte("new agent binary")
	sum := sha256.Sum256(binary)
	info := VersionInfo{Version: "9.9.9", DownloadURL: "https://x/agent.exe", SHA256: hex.EncodeToString(sum[:])}

	checksum, signature, err := validateUpdateMetadata(info)
	if err != nil {
		t.Fatalf("valid metadata rejected: %v", err)
	}
	if err := verifyUpdateBinary(binary, checksum, signature); err != nil {
		t.Fatalf("valid binary rejected: %v", err)
	}
	if err := verifyUpdateBinary([]byte("tampered"), checksum, signature); err == nil {
		t.Fatal("tampered binary accepted")
	}
	for _, bad := range []string{"", "zz", hex.EncodeToString(sum[:16])} {
		info.SHA256 = bad
		if _, _, err := validateUpdateMetadata(info); err == nil {
			t.Errorf("checksum %q accepted", bad)
		}
	}
}

func TestUpdateSignatureMandatoryWhenKeyEmbedded(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	previous := updatePublicKey
	updatePublicKey = base64.StdEncoding.EncodeToString(publicKey)
	defer func() { updatePublicKey = previous }()

	binary := []byte("signed binary")
	sum := sha256.Sum256(binary)
	info := VersionInfo{Version: "9.9.9", DownloadURL: "https://x/agent.exe", SHA256: hex.EncodeToString(sum[:])}
	if _, _, err := validateUpdateMetadata(info); err == nil {
		t.Fatal("missing signature accepted with embedded key")
	}

	info.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, binary))
	checksum, signature, err := validateUpdateMetadata(info)
	if err != nil {
		t.Fatalf("valid signed metadata rejected: %v", err)
	}
	if err := verifyUpdateBinary(binary, checksum, signature); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	if err := verifyUpdateBinary(binary, checksum, ed25519.Sign(otherKey, binary)); err == nil {
		t.Fatal("signature from another key accepted")
	}
}

func TestApplyUpdateRefusesUnknownUpdate(t *testing.T) {
	if err := ApplyUpdate("https://unknown.example.com/agent.exe"); err == nil {
		t.Fatal("update without server metadata accepted")
	}
}

func TestReconnectDelayBackoff(t *testing.T) {
	for attempt := 0; attempt < 20; attempt++ {
		d := reconnectDelay(attempt)
		if d <= 0 || d > reconnectMaxDelay {
			t.Fatalf("attempt %d: delay %v out of bounds", attempt, d)
		}
	}
	if d := reconnectDelay(10); d < reconnectMaxDelay/2 {
		t.Fatalf("expected capped delay near max, got %v", d)
	}
}

func TestTerminalStatusesResentUntilConfirmed(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	store, err := newPrintJobStore()
	if err != nil {
		t.Fatal(err)
	}
	job := PrintJob{JobID: "job-1", OrderID: "o", CustomerName: "c", DriveFolderID: "f", Files: []PrintJobFile{{Name: "a.jpg", DriveFileID: "d", Type: "foto", PrinterRole: "photo"}}}
	if _, _, err := store.receive(job); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.start(job.JobID); err != nil {
		t.Fatal(err)
	}
	if err := store.complete(job.JobID, nil); err != nil {
		t.Fatal(err)
	}
	if got := store.terminalJobs(); len(got) != 1 {
		t.Fatalf("expected unconfirmed terminal job, got %d", len(got))
	}
	if err := store.confirm(job.JobID, jobStatusPrinted); err != nil {
		t.Fatal(err)
	}
	if got := store.terminalJobs(); len(got) != 0 {
		t.Fatalf("confirmed job still resent: %#v", got)
	}

	// Old unconfirmed failures are not resent.
	if _, _, err := store.receive(PrintJob{JobID: "job-2", OrderID: "o2", CustomerName: "c", DriveFolderID: "f", Files: job.Files}); err != nil {
		t.Fatal(err)
	}
	_, _, _ = store.start("job-2")
	_ = store.complete("job-2", errors.New("boom"))
	store.mu.Lock()
	entry := store.jobs["job-2"]
	entry.UpdatedAt = time.Now().Add(-48 * time.Hour)
	store.jobs["job-2"] = entry
	store.mu.Unlock()
	if got := store.terminalJobs(); len(got) != 0 {
		t.Fatalf("stale failure resent: %#v", got)
	}
}
