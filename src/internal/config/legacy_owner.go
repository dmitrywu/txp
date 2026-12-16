package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"txp/internal/model"
)

type legacyOwner struct {
	LibraryID   string `json:"library_id"`
	FilenameKey string `json:"filename_key"`
}

func legacyFilenameKey(path string) string {
	// Windows filenames are normally case-insensitive. Hashing the basename also
	// keeps the data path valid and fixed-length for Unicode and long filenames.
	name := strings.ToUpper(filepath.Base(path))
	return SHA256Hex([]byte(name))[:32]
}

// LegacyCatalogPath returns the migration destination and identifies the data
// directory for a legacy library even before a JSON catalog exists.
func LegacyCatalogPath(legacyPath, exeDir string) string {
	if strings.EqualFold(filepath.Clean(legacyPath), filepath.Join(exeDir, "config.txt")) {
		return filepath.Join(exeDir, "data", "catalog.json")
	}
	return filepath.Join(filepath.Dir(legacyPath), ".txp-libraries", legacyFilenameKey(legacyPath), "catalog.json")
}

// LegacyOwnerPath returns the owner record stored next to the library sidecars.
func LegacyOwnerPath(catalogPath string) string {
	return filepath.Join(filepath.Dir(catalogPath), "legacy-library.json")
}

func readLegacyOwner(legacyPath, catalogPath string) (legacyOwner, error) {
	raw, err := os.ReadFile(LegacyOwnerPath(catalogPath))
	if err != nil {
		return legacyOwner{}, err
	}
	var owner legacyOwner
	if err := decodeStrict(raw, &owner, DefaultMaxJSONBytes); err != nil {
		return legacyOwner{}, fmt.Errorf("read legacy library owner: %w", err)
	}
	if !model.IsValidUUIDv4(owner.LibraryID) || owner.FilenameKey != legacyFilenameKey(legacyPath) {
		return legacyOwner{}, errors.New("legacy library owner does not match the selected TXT file")
	}
	return owner, nil
}

// VerifyLegacyOwner checks that the saved identity still matches the loaded one.
func VerifyLegacyOwner(legacyPath, catalogPath, libraryID string) error {
	owner, err := readLegacyOwner(legacyPath, catalogPath)
	if err != nil {
		return err
	}
	if owner.LibraryID != libraryID {
		return errors.New("legacy library ID changed")
	}
	return nil
}

// SaveLegacyOwner records the original projection ID using create-only
// publication. If another reader already recorded the same owner, it wins.
func SaveLegacyOwner(legacyPath, catalogPath, libraryID string, replacer FileReplacer) error {
	if !model.IsValidUUIDv4(libraryID) {
		return errors.New("invalid legacy library ID")
	}
	owner := legacyOwner{LibraryID: libraryID, FilenameKey: legacyFilenameKey(legacyPath)}
	raw, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	result := SafeSave(SafeSaveOptions{
		TargetPath: LegacyOwnerPath(catalogPath), Data: append(raw, '\n'),
		ExpectedAbsent: true, AllowCreateNew: true, Replacer: replacer,
	})
	if result.Outcome == SaveVerified {
		return nil
	}
	if errors.Is(result.Err, ErrExternalConflict) {
		if existing, err := readLegacyOwner(legacyPath, catalogPath); err == nil && existing == owner {
			return nil
		}
	}
	return fmt.Errorf("save legacy library owner: %w", result.Err)
}

// IsMigratedLegacyCatalog checks ownership without modifying the TXT or JSON
// files. An unrelated or invalid catalog never redirects legacy startup.
func IsMigratedLegacyCatalog(legacyPath, catalogPath string) bool {
	owner, err := readLegacyOwner(legacyPath, catalogPath)
	if err != nil {
		return false
	}
	catalog, _, err := ReadCatalogJSON(catalogPath)
	return err == nil && catalog.LibraryID == owner.LibraryID
}
