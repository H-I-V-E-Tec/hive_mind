package server

import (
	"context"
	"testing"
)

func TestScopeStatusReturnsApprovedRulesToReader(t *testing.T) {
	q := newMemoryQdrant()
	writer, root := specWorker(t, q)
	writeScopeFixture(t, root, `[{"action":"include","asset_type":"wildcard_domain","value":"*.Example.com"},{"action":"exclude","asset_type":"host","value":"admin.example.com"}]`)
	if _, err := writer.SyncWorkspace(context.Background()); err != nil {
		t.Fatal(err)
	}
	preview, err := writer.ScopeApprovalPreview("acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.ApproveScopeRevision(context.Background(), "acme", preview.SHA256); err != nil {
		t.Fatal(err)
	}

	reader, _ := specWorkerAs(t, q, "reader-1", "", RoleReader)
	status, err := reader.ScopeStatus(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "approved" || status.ScopeRevision != preview.SHA256 || len(status.Rules) != 2 {
		t.Fatalf("unexpected status: %+v", status)
	}
	if status.Rules[0] != (ScopeStatusRule{Action: "include", AssetType: "wildcard_domain", Value: "*.example.com"}) ||
		status.Rules[1] != (ScopeStatusRule{Action: "exclude", AssetType: "host", Value: "admin.example.com"}) {
		t.Fatalf("rules are not normalized: %+v", status.Rules)
	}
}

func TestScopeStatusUnapprovedProgramWritesNothing(t *testing.T) {
	q := newMemoryQdrant()
	reader, _ := specWorkerAs(t, q, "reader-1", "", RoleReader)
	before := len(q.points["hive_data__control"])
	status, err := reader.ScopeStatus(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "unapproved" || status.ScopeRevision != "unapproved" || status.Rules == nil || len(status.Rules) != 0 {
		t.Fatalf("unexpected status: %+v", status)
	}
	if after := len(q.points["hive_data__control"]); after != before {
		t.Fatalf("scope status wrote control records: %d -> %d", before, after)
	}
}

func TestScopeStatusRejectsInvalidProgramID(t *testing.T) {
	reader, _ := specWorkerAs(t, newMemoryQdrant(), "reader-1", "", RoleReader)
	if _, err := reader.ScopeStatus(context.Background(), "../acme"); err == nil {
		t.Fatal("invalid program_id accepted")
	}
}
