package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"txp/internal/config"
	"txp/internal/model"
)

func auditStore(t *testing.T, fileBacked bool) (*Store, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	catPath := filepath.Join(dir, "data", "catalog.json")
	panPath := filepath.Join(dir, "data", "panels.json")
	if err := os.MkdirAll(filepath.Dir(catPath), 0755); err != nil {
		t.Fatal(err)
	}
	src := model.NewInlineSource("original")
	if fileBacked {
		if err := os.WriteFile(filepath.Join(dir, "source.txt"), []byte("original"), 0644); err != nil {
			t.Fatal(err)
		}
		src = model.NewFileSource("source.txt")
	}
	tpl, err := model.NewTemplate("Template", src)
	if err != nil {
		t.Fatal(err)
	}
	libID, err := model.NewUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(model.Catalog{SchemaVersion: 1, LibraryID: libID, Templates: []model.Template{tpl}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catPath, raw, 0644); err != nil {
		t.Fatal(err)
	}
	s := NewStore(catPath, panPath, dir, filepath.Join(dir, "backups"), nil)
	if _, err := s.LoadFromDisk(); err != nil {
		t.Fatal(err)
	}
	return s, tpl.ID, catPath, panPath
}

func TestRegressionNoOpReloadMustNotInvalidateTextEdit(t *testing.T) {
	for _, fileBacked := range []bool{false, true} {
		name := "inline"
		if fileBacked {
			name = "file"
		}
		t.Run(name, func(t *testing.T) {
			s, id, _, _ := auditStore(t, fileBacked)
			sess, err := s.BeginEdit(id)
			if err != nil {
				t.Fatal(err)
			}
			before := s.Current()
			if _, err := s.ReloadSmart(false, ""); err != nil {
				t.Fatal(err)
			}
			after := s.Current()
			if before != after {
				t.Fatal("unchanged disk replaced the immutable snapshot")
			}
			res := s.SaveEdit(sess, "user edit")
			if res.Outcome != config.SaveVerified {
				t.Fatalf("unchanged disk invalidated edit: generation %d -> %d; same hash=%t; result=%s; err=%v", before.Generation, after.Generation, before.CatalogSHA256 == after.CatalogSHA256, res.Outcome, res.Err)
			}
		})
	}
}

func TestRegressionPanelExternalChangeMustNotBeSilentlyOverwritten(t *testing.T) {
	s, id, _, panPath := auditStore(t, false)
	p, res := s.CreatePanel("original name", 1, 1)
	if res.Outcome != config.SaveVerified {
		t.Fatal(res.Err)
	}
	raw, err := os.ReadFile(panPath)
	if err != nil {
		t.Fatal(err)
	}
	pf, _, err := config.ParsePanelsJSON(raw, s.Current().Catalog)
	if err != nil {
		t.Fatal(err)
	}
	pf.Panels[0].Name = "external edit"
	changed, err := json.Marshal(pf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(panPath, changed, 0644); err != nil {
		t.Fatal(err)
	}
	res = s.SetPanelCell(p.ID, 0, 0, model.Cell{TemplateID: &id})
	if res.Outcome != config.SaveVerified {
		return
	} // A conflict rejection is acceptable.
	raw, err = os.ReadFile(panPath)
	if err != nil {
		t.Fatal(err)
	}
	pf, _, err = config.ParsePanelsJSON(raw, s.Current().Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if pf.Panels[0].Name != "external edit" {
		t.Fatalf("silent lost update: operation reported %s but external panel name became %q", res.Outcome, pf.Panels[0].Name)
	}
}

func TestRegressionLegacyReloadMustPreserveTemplateIdentity(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "config.txt")
	if err := os.WriteFile(legacyPath, []byte("[trigger]: :hello\nkey: A\nreplace: hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	s := NewStore(filepath.Join(dir, "catalog.json"), "", dir, filepath.Join(dir, "backups"), nil)
	first, err := s.LoadLegacyCompatibility(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	id := first.Catalog.Templates[0].ID
	second, err := s.ReloadSmart(true, legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.FindTemplate(id); !ok {
		// No clipboard operation occurs: template lookup fails before exec is touched.
		rep, insertErr := s.ExecuteTemplateCopy(context.Background(), nil, id, nil)
		t.Fatalf("same legacy bytes changed identity: library %s -> %s; template %s -> %s; retained UI id fails copy: outcome=%s reason=%s err=%v", first.Catalog.LibraryID, second.Catalog.LibraryID, id, second.Catalog.Templates[0].ID, rep.Outcome, rep.Reason, insertErr)
	}
}
