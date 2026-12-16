package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"txp/internal/config"
	"txp/internal/model"
)

var (
	ErrPanelEditConflict      = errors.New("panel changed since editing began")
	ErrPanelNotFound          = errors.New("panel not found")
	ErrPanelResizeWouldDrop   = errors.New("shrinking grid would discard occupied cells")
	ErrInvalidCellCoordinates = errors.New("panel cell index out of range")
)

// MonitorRect represents a monitor's logical DIP work area for panel placement clamping.
type MonitorRect struct {
	ID     string
	Left   float64
	Top    float64
	Right  float64
	Bottom float64
}

// ClampPlacement ensures a panel placement fits visibly inside an available monitor work area.
func ClampPlacement(p *model.Placement, monitors []MonitorRect) model.Placement {
	const defaultW, defaultH = 320.0, 240.0
	if len(monitors) == 0 {
		if p == nil {
			return model.Placement{X: 24, Y: 24, Width: defaultW, Height: defaultH}
		}
		return *p
	}

	target := monitors[0]
	if p != nil && p.Monitor != nil {
		for _, m := range monitors {
			if m.ID == *p.Monitor {
				target = m
				break
			}
		}
	} else if p != nil {
		// Pick monitor whose work area contains the top-left or center if known.
		for _, m := range monitors {
			if p.X >= m.Left && p.X < m.Right && p.Y >= m.Top && p.Y < m.Bottom {
				target = m
				break
			}
		}
	}

	monID := target.ID
	w, h := defaultW, defaultH
	x, y := target.Left+24, target.Top+24
	if p != nil {
		if p.Width > 0 {
			w = p.Width
		}
		if p.Height > 0 {
			h = p.Height
		}
		x = p.X
		y = p.Y
	}
	maxW := target.Right - target.Left
	maxH := target.Bottom - target.Top
	if maxW > 0 && w > maxW {
		w = maxW
	}
	if maxH > 0 && h > maxH {
		h = maxH
	}
	if x < target.Left {
		x = target.Left
	}
	if y < target.Top {
		y = target.Top
	}
	if x+w > target.Right {
		x = target.Right - w
	}
	if y+h > target.Bottom {
		y = target.Bottom - h
	}
	if x < target.Left {
		x = target.Left
	}
	if y < target.Top {
		y = target.Top
	}

	return model.Placement{
		Monitor: &monID,
		X:       x,
		Y:       y,
		Width:   w,
		Height:  h,
	}
}

func (s *Store) ensurePanelsLocked(cur *RuntimeSnapshot) (*model.PanelsFile, string) {
	if cur.Panels != nil {
		return clonePanels(cur.Panels), cur.PanelsSHA256
	}
	return &model.PanelsFile{SchemaVersion: model.SchemaVersion, LibraryID: cur.Catalog.LibraryID, Panels: []model.Panel{}}, ""
}

func (s *Store) savePanelsLocked(cur *RuntimeSnapshot, pf *model.PanelsFile, expectedHash string) config.SaveResult {
	catalogPath := s.activeCatalogPathLocked()
	checkCatalog := func() error {
		hash, exists, err := config.FileSHA256(catalogPath)
		if err != nil {
			return err
		}
		if !exists || hash != cur.CatalogSHA256 {
			return ErrEditConflict
		}
		if s.activeLegacy && s.catalogPath != "" {
			if err := config.VerifyLegacyOwner(catalogPath, s.catalogPath, cur.Catalog.LibraryID); err != nil {
				return fmt.Errorf("%w: %w", ErrEditConflict, err)
			}
		}
		return nil
	}
	if err := checkCatalog(); err != nil {
		return saveFailure(err)
	}
	errs, dangling := model.ValidatePanels(pf, cur.Catalog)
	if len(errs) > 0 {
		return saveFailure(errs[0])
	}
	data, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		return saveFailure(err)
	}
	data = append(data, '\n')
	if _, _, err := config.ParsePanelsJSON(data, cur.Catalog); err != nil {
		return saveFailure(err)
	}
	// Always check the snapshot's file version, even for an in-memory no-op.
	if reflect.DeepEqual(cur.Panels, pf) {
		hash, exists, err := config.FileSHA256(s.panelsPath)
		if err != nil {
			return saveFailure(err)
		}
		if !exists || hash != expectedHash {
			return saveFailure(config.ErrExternalConflict)
		}
		return config.SaveResult{Outcome: config.SaveVerified, NewSHA256: hash}
	}
	result := config.SafeSave(config.SafeSaveOptions{
		TargetPath: s.panelsPath, Data: data,
		ExpectedSHA256: expectedHash, ExpectedAbsent: expectedHash == "", AllowCreateNew: expectedHash == "",
		BackupDir: s.backupDir, Replacer: s.replacer, PreReplaceHook: checkCatalog,
	})
	if result.Outcome != config.SaveVerified {
		return result
	}
	if _, err := s.publishCandidateLocked(cur.Generation, cur.Catalog, cur.CatalogSHA256, pf, result.NewSHA256, dangling); err != nil {
		result.Outcome = config.SaveRecoveryRequired
		result.Err = err
	}
	return result
}

// CreatePanel adds a new rows x columns panel and persists data/panels.json via SafeSave.
func (s *Store) CreatePanel(name string, rows, cols int) (model.Panel, config.SaveResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.current.Load()
	if cur == nil || cur.Catalog == nil {
		return model.Panel{}, config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: errors.New("no catalog loaded")}
	}
	if rows < 1 || rows > 16 || cols < 1 || cols > 16 {
		return model.Panel{}, config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: errors.New("rows and columns must be 1..16")}
	}
	id, err := model.NewUUIDv4()
	if err != nil {
		return model.Panel{}, config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: err}
	}
	cells := make([]model.Cell, rows*cols)
	panel := model.Panel{
		ID:          id,
		Name:        name,
		Rows:        rows,
		Columns:     cols,
		Cells:       cells,
		AlwaysOnTop: true,
		Opacity:     1,
		ShowLabels:  true,
	}
	pf, expHash := s.ensurePanelsLocked(cur)
	pf.Panels = append(pf.Panels, panel)
	res := s.savePanelsLocked(cur, pf, expHash)
	return panel, res
}

// ResizePanel resizes rows x columns while preserving row/column positions and refusing
// to silently drop occupied cells unless allowClearOccupied is explicitly true.
func (s *Store) ResizePanel(panelID string, newRows, newCols int, allowClearOccupied bool) config.SaveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.current.Load()
	if cur == nil || cur.Catalog == nil || cur.Panels == nil {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrPanelNotFound}
	}
	if newRows < 1 || newRows > 16 || newCols < 1 || newCols > 16 {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: errors.New("rows and columns must be 1..16")}
	}
	pf, expHash := s.ensurePanelsLocked(cur)
	idx := -1
	for i := range pf.Panels {
		if pf.Panels[i].ID == panelID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrPanelNotFound}
	}
	old := pf.Panels[idx]
	nextCells := make([]model.Cell, newRows*newCols)
	for r := 0; r < old.Rows; r++ {
		for c := 0; c < old.Columns; c++ {
			cell := old.Cells[r*old.Columns+c]
			if r < newRows && c < newCols {
				nextCells[r*newCols+c] = cell
			} else if cell.TemplateID != nil && !allowClearOccupied {
				return config.SaveResult{
					Outcome: config.SaveNotSavedIntact,
					Err:     fmt.Errorf("%w at row=%d col=%d", ErrPanelResizeWouldDrop, r+1, c+1),
				}
			}
		}
	}
	pf.Panels[idx].Rows = newRows
	pf.Panels[idx].Columns = newCols
	pf.Panels[idx].Cells = nextCells
	return s.savePanelsLocked(cur, pf, expHash)
}

// SetPanelCell assigns or clears a single cell in a panel.
func (s *Store) SetPanelCell(panelID string, row, col int, cell model.Cell) config.SaveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.current.Load()
	if cur == nil || cur.Catalog == nil || cur.Panels == nil {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrPanelNotFound}
	}
	pf, expHash := s.ensurePanelsLocked(cur)
	for i := range pf.Panels {
		if pf.Panels[i].ID == panelID {
			p := &pf.Panels[i]
			if row < 0 || row >= p.Rows || col < 0 || col >= p.Columns {
				return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrInvalidCellCoordinates}
			}
			if cell.TemplateID == nil {
				cell.Label = nil
				cell.Icon = nil
			}
			p.Cells[row*p.Columns+col] = CloneCell(cell)
			return s.savePanelsLocked(cur, pf, expHash)
		}
	}
	return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrPanelNotFound}
}

// UpdatePanel updates panel metadata/placement/display flags via SafeSave.
func (s *Store) UpdatePanel(updated model.Panel) config.SaveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.current.Load()
	if cur == nil || cur.Catalog == nil || cur.Panels == nil {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrPanelNotFound}
	}
	pf, expHash := s.ensurePanelsLocked(cur)
	for i := range pf.Panels {
		if pf.Panels[i].ID == updated.ID {
			pf.Panels[i] = ClonePanel(updated)
			return s.savePanelsLocked(cur, pf, expHash)
		}
	}
	return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrPanelNotFound}
}

// DeletePanel deletes a panel by ID without affecting templates.
func (s *Store) DeletePanel(panelID string) config.SaveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.current.Load()
	if cur == nil || cur.Catalog == nil || cur.Panels == nil {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrPanelNotFound}
	}
	pf, expHash := s.ensurePanelsLocked(cur)
	idx := -1
	for i := range pf.Panels {
		if pf.Panels[i].ID == panelID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: ErrPanelNotFound}
	}
	pf.Panels = append(pf.Panels[:idx], pf.Panels[idx+1:]...)
	return s.savePanelsLocked(cur, pf, expHash)
}

func (s *Store) panelMutationBaseLocked() (*RuntimeSnapshot, error) {
	if s.current.Load() == nil {
		return nil, errors.New("no loaded catalog")
	}
	return s.reloadCurrentLocked()
}

// UpdatePanelIfUnchanged refuses to overwrite a form whose original panel has
// changed. Changes to other panels are loaded and preserved.
func (s *Store) UpdatePanelIfUnchanged(base, updated model.Panel) config.SaveResult {
	if base.ID != updated.ID {
		return saveFailure(errors.New("panel identity cannot change"))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.panelMutationBaseLocked()
	if err != nil {
		return saveFailure(err)
	}
	if cur.Panels == nil {
		return saveFailure(ErrPanelNotFound)
	}
	pf, hash := s.ensurePanelsLocked(cur)
	for i, p := range pf.Panels {
		if p.ID == base.ID {
			if !reflect.DeepEqual(ClonePanel(p), ClonePanel(base)) {
				return saveFailure(ErrPanelEditConflict)
			}
			pf.Panels[i] = ClonePanel(updated)
			return s.savePanelsLocked(cur, pf, hash)
		}
	}
	return saveFailure(ErrPanelNotFound)
}

// SetPanelCellIfUnchanged compares the actual selected cell with the form's
// baseline and preserves edits elsewhere in the panel.
func (s *Store) SetPanelCellIfUnchanged(panelID string, row, col int, base, cell model.Cell) config.SaveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.panelMutationBaseLocked()
	if err != nil {
		return saveFailure(err)
	}
	if cur.Panels == nil {
		return saveFailure(ErrPanelNotFound)
	}
	pf, hash := s.ensurePanelsLocked(cur)
	for i := range pf.Panels {
		p := &pf.Panels[i]
		if p.ID != panelID {
			continue
		}
		if row < 0 || row >= p.Rows || col < 0 || col >= p.Columns {
			return saveFailure(ErrInvalidCellCoordinates)
		}
		pos := row*p.Columns + col
		if !reflect.DeepEqual(p.Cells[pos], base) {
			return saveFailure(ErrPanelEditConflict)
		}
		if cell.TemplateID == nil {
			cell.Label = nil
			cell.Icon = nil
		}
		p.Cells[pos] = CloneCell(cell)
		return s.savePanelsLocked(cur, pf, hash)
	}
	return saveFailure(ErrPanelNotFound)
}

func CloneCell(c model.Cell) model.Cell {
	clone := func(s *string) *string {
		if s == nil {
			return nil
		}
		v := *s
		return &v
	}
	return model.Cell{TemplateID: clone(c.TemplateID), Label: clone(c.Label), Icon: clone(c.Icon)}
}

func ClonePanel(p model.Panel) model.Panel {
	out := p
	out.Cells = make([]model.Cell, len(p.Cells))
	for i, c := range p.Cells {
		out.Cells[i] = CloneCell(c)
	}
	if p.Hotkey != nil {
		v := *p.Hotkey
		out.Hotkey = &v
	}
	if p.Placement != nil {
		pl := *p.Placement
		if pl.Monitor != nil {
			v := *pl.Monitor
			pl.Monitor = &v
		}
		out.Placement = &pl
	}
	return out
}

func clonePanels(pf *model.PanelsFile) *model.PanelsFile {
	if pf == nil {
		return nil
	}
	out := &model.PanelsFile{SchemaVersion: pf.SchemaVersion, LibraryID: pf.LibraryID, Panels: make([]model.Panel, len(pf.Panels))}
	for i, p := range pf.Panels {
		out.Panels[i] = ClonePanel(p)
	}
	return out
}

// LoadPanelsIfPresent loads panels.json if present without creating a file when missing.
func LoadPanelsIfPresent(panelsPath string, cat *model.Catalog) (*model.PanelsFile, []string, error) {
	pf, _, dangling, err := readPanelsFile(panelsPath, cat)
	return pf, dangling, err
}

func readPanelsFile(panelsPath string, cat *model.Catalog) (*model.PanelsFile, string, []string, error) {
	if panelsPath == "" {
		return nil, "", nil, nil
	}
	raw, err := os.ReadFile(panelsPath)
	if os.IsNotExist(err) {
		return nil, "", nil, nil
	}
	if err != nil {
		return nil, "", nil, err
	}
	pf, dangling, err := config.ParsePanelsJSON(raw, cat)
	if err != nil {
		return nil, "", nil, err
	}
	return pf, config.SHA256Hex(raw), dangling, nil
}

// EnsurePanelsDir ensures parent directory exists for panels.json when saving.
func EnsurePanelsDir(panelsPath string) error {
	return os.MkdirAll(filepath.Dir(panelsPath), 0755)
}
