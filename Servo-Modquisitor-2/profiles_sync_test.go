package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestComputeModsSignature(t *testing.T) {
	dir := t.TempDir()

	// Пустая папка
	sig1, err := ComputeModsSignature(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if sig1 == "" {
		t.Error("signature for empty dir should not be empty")
	}

	// Добавляем файл
	file1 := filepath.Join(dir, "file1.txt")
	if err := os.WriteFile(file1, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	sig2, err := ComputeModsSignature(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if sig1 == sig2 {
		t.Error("signature should change after adding file")
	}

	// Меняем содержимое
	if err := os.WriteFile(file1, []byte("world"), 0644); err != nil {
		t.Fatal(err)
	}
	sig3, err := ComputeModsSignature(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if sig2 == sig3 {
		t.Error("signature should change after modifying file content")
	}

	// Меняем время модификации (не содержимое)
	newTime := time.Now().Add(1 * time.Hour)
	if err := os.Chtimes(file1, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	sig4, err := ComputeModsSignature(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if sig3 == sig4 {
		t.Error("signature should change after touching file")
	}
}

func TestComputeModsSignatureSkipIgnored(t *testing.T) {
	dir := t.TempDir()

	// Обычный мод — участвует в сигнатуре всегда.
	regular := filepath.Join(dir, "regular_mod")
	if err := os.MkdirAll(regular, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(regular, "regular_mod.mod"), []byte("-- mod"), 0644); err != nil {
		t.Fatal(err)
	}

	// Ignored-папка — участвует только при skipIgnored=false.
	ignored := filepath.Join(dir, "_assets")
	if err := os.MkdirAll(ignored, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ignored, ".smqignore"), []byte("# ignored"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ignored, "asset.bin"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}

	// Снимок до правки ignored.
	legacyBefore, err := ComputeModsSignature(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	skipBefore, err := ComputeModsSignature(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if legacyBefore == skipBefore {
		t.Error("legacy and skipIgnored signatures should differ when ignored folders exist")
	}

	// Меняем содержимое ignored-папки.
	if err := os.WriteFile(filepath.Join(ignored, "asset.bin"), []byte("modified-data"), 0644); err != nil {
		t.Fatal(err)
	}
	// И трогаем mtime — чтобы гарантированно отличить, даже если размер совпал бы.
	newTime := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(filepath.Join(ignored, "asset.bin"), newTime, newTime); err != nil {
		t.Fatal(err)
	}

	legacyAfter, err := ComputeModsSignature(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	skipAfter, err := ComputeModsSignature(dir, true)
	if err != nil {
		t.Fatal(err)
	}

	// Legacy-сигнатура обязана измениться — она видит ignored.
	if legacyBefore == legacyAfter {
		t.Error("legacy signature should change after modifying ignored folder contents")
	}
	// А skipIgnored — нет: ignored-папки полностью пропущены.
	if skipBefore != skipAfter {
		t.Error("skipIgnored signature should NOT change after modifying ignored folder contents")
	}

	// Меняем содержимое обычного мода — теперь обе сигнатуры обязаны измениться.
	if err := os.WriteFile(filepath.Join(regular, "regular_mod.mod"), []byte("-- modified"), 0644); err != nil {
		t.Fatal(err)
	}
	legacyAfter2, err := ComputeModsSignature(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	skipAfter2, err := ComputeModsSignature(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if legacyAfter == legacyAfter2 {
		t.Error("legacy signature should change after modifying regular mod")
	}
	if skipAfter == skipAfter2 {
		t.Error("skipIgnored signature should change after modifying regular mod")
	}
}

func TestComputeModsSignatureOnlyIgnored(t *testing.T) {
	// Папка содержит только ignored-подпапку. skipIgnored=true должна
	// дать сигнатуру пустой папки (та же, что и для t.TempDir()).
	dirWithIgnored := t.TempDir()
	ignored := filepath.Join(dirWithIgnored, "_assets")
	if err := os.MkdirAll(ignored, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ignored, ".smqignore"), []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ignored, "big.bin"), []byte("xxxxx"), 0644); err != nil {
		t.Fatal(err)
	}

	emptyDir := t.TempDir()

	skipSig, err := ComputeModsSignature(dirWithIgnored, true)
	if err != nil {
		t.Fatal(err)
	}
	emptySig, err := ComputeModsSignature(emptyDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if skipSig != emptySig {
		t.Errorf(
			"skipIgnored signature of dir with only ignored subfolder should equal empty dir: got %s, want %s",
			skipSig, emptySig)
	}

	// А без skipIgnored — отличается.
	legacySig, err := ComputeModsSignature(dirWithIgnored, false)
	if err != nil {
		t.Fatal(err)
	}
	if legacySig == skipSig {
		t.Error("legacy signature should differ from skipIgnored when only ignored folder exists")
	}
}
