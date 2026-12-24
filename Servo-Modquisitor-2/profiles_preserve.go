// Servo-Modquisitor-2/profiles_preserve.go
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"Servo-Modquisitor/checks"
)

// collectIgnoredInDir обходит верхний уровень dir и возвращает имена
// папок, содержащих .smqignore. Используется при preserve-dance и
// при фильтрации копирования.
func collectIgnoredInDir(dir string) []string {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		isDir := e.IsDir()
		if !isDir {
			if e.Type()&os.ModeSymlink == 0 {
				continue
			}
			info, err := os.Stat(filepath.Join(dir, e.Name()))
			if err != nil || !info.IsDir() {
				continue
			}
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name(), checks.IgnoreMarkerFile)); err == nil {
			out = append(out, e.Name())
		}
	}
	return out
}

// collectIgnoredAsSet — та же логика, что collectIgnoredInDir, но
// возвращает map для быстрого lookup в filteredCopyPath. nil, если
// ignored-папок нет (значит, filteredCopyPath сведётся к обычному
// copyPath).
func collectIgnoredAsSet(dir string) map[string]bool {
	names := collectIgnoredInDir(dir)
	if len(names) == 0 {
		return nil
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}

// filteredCopyPath — вариант copyPath, который пропускает на верхнем
// уровне папки с именами из skipSet (целиком, включая содержимое).
//
// Используется при синхронизации game/mods → profile/mods и
// profile/mods → game/mods (staging). Пропускаем только на верхнем
// уровне: если .smqignore лежит во вложенной папке, это уже не наша
// забота — копируем как обычно.
func filteredCopyPath(src, dst string, skipSet map[string]bool) error {
	if len(skipSet) == 0 {
		return copyPath(src, dst)
	}
	srcInfo, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !srcInfo.IsDir() {
		// одиночный файл — фильтровать нечего
		return copyPath(src, dst)
	}

	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if relPath == "." {
			return os.MkdirAll(dst, 0755)
		}
		// Верхний уровень: пропускаем по имени.
		if !strings.ContainsRune(relPath, filepath.Separator) && info.IsDir() {
			if skipSet[info.Name()] {
				return filepath.SkipDir
			}
		}

		targetPath := filepath.Join(dst, relPath)

		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
				return err
			}
			if _, err := os.Lstat(targetPath); err == nil {
				if err := os.Remove(targetPath); err != nil {
					return err
				}
			}
			return os.Symlink(linkTarget, targetPath)
		}

		if info.IsDir() {
			return os.MkdirAll(targetPath, 0755)
		}

		return copyFileStream(path, targetPath)
	})
}

// preserveIgnoredForSwap переносит ignored-папки из game/mods в соседнюю
// game/mods.preserved через os.Rename (та же ФС → O(1), даже если внутри
// гигабайты ассетов). Возвращает путь preserved и список перенесённых
// имён.
//
// Если preserved уже существует (например, осталось после сбоя), сначала
// восстанавливаем его содержимое в game/mods, чтобы не смешивать две
// «партии» ignored.
//
// Вызывающая сторона обязана в конце вызвать restorePreservedAfterSwap
// (или rollbackPreserved при ошибке).
func (app *App) preserveIgnoredForSwap(gamePath string) (string, []string, error) {
	preserved := gamePath + ".preserved"

	// Восстановим то, что могло остаться с прошлого сбоя, чтобы
	// preserved был чистым контейнером для текущего swap.
	if _, err := os.Stat(preserved); err == nil {
		app.appendLogToFile("preserveIgnoredForSwap: stale preserved detected, restoring first")
		if err := app.restorePreservedAfterSwap(gamePath, preserved); err != nil {
			app.appendLogToFile(fmt.Sprintf(
				"preserveIgnoredForSwap: restore stale preserved: %v", err))
		}
	}

	ignored := collectIgnoredInDir(gamePath)
	if len(ignored) == 0 {
		return preserved, nil, nil
	}

	if err := os.MkdirAll(preserved, 0755); err != nil {
		return preserved, nil, fmt.Errorf("mkdir preserved: %w", err)
	}

	var moved []string
	for _, name := range ignored {
		src := filepath.Join(gamePath, name)
		dst := filepath.Join(preserved, name)
		if err := os.Rename(src, dst); err != nil {
			// Откатываем то, что успели перенести
			for _, m := range moved {
				_ = os.Rename(filepath.Join(preserved, m), filepath.Join(gamePath, m))
			}
			_ = os.RemoveAll(preserved)
			return preserved, nil, fmt.Errorf("rename %q to preserved: %w", name, err)
		}
		moved = append(moved, name)
	}
	return preserved, moved, nil
}

// restorePreservedAfterSwap возвращает содержимое preserved обратно в
// gamePath. Идемпотентна: если preserved пуст или отсутствует — ничего
// не делает.
//
// При коллизии (в gamePath уже есть папка с тем же именем) ignored
// побеждает — это его «родное» место. Копия в gamePath удаляется.
func (app *App) restorePreservedAfterSwap(gamePath, preserved string) error {
	if _, err := os.Stat(preserved); os.IsNotExist(err) {
		return nil
	}
	entries, err := os.ReadDir(preserved)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(gamePath, 0755); err != nil {
		return err
	}
	var firstErr error
	for _, e := range entries {
		src := filepath.Join(preserved, e.Name())
		dst := filepath.Join(gamePath, e.Name())
		if _, err := os.Lstat(dst); err == nil {
			if err := os.RemoveAll(dst); err != nil {
				app.appendLogToFile(fmt.Sprintf(
					"restorePreservedAfterSwap: remove conflict %q: %v", dst, err))
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
		}
		if err := os.Rename(src, dst); err != nil {
			app.appendLogToFile(fmt.Sprintf(
				"restorePreservedAfterSwap: rename %q: %v", e.Name(), err))
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	_ = os.RemoveAll(preserved)
	return firstErr
}

// rollbackPreserved — вернуть preserved обратно в gamePath после
// частичной ошибки. Семантически то же, что restorePreservedAfterSwap.
func (app *App) rollbackPreserved(gamePath, preserved string) {
	if err := app.restorePreservedAfterSwap(gamePath, preserved); err != nil {
		app.appendLogToFile(fmt.Sprintf("rollbackPreserved: %v", err))
	}
}

// restorePreservedModsOnStartup — восстановление после сбоя: если
// осталось game/mods.preserved (значит, switchProfileAsync или
// resetGameModsFromActiveProfile упали на середине), вернуть
// содержимое в game/mods. Также подбирает осиротевший
// game/mods.staging, если game/mods отсутствует.
//
// Вызывать в main.go сразу после initializePaths — до loadDataAfterInit
// и initProfiles, чтобы UI увидел уже восстановленный список.
func (app *App) restorePreservedModsOnStartup() {
	app.cfgMutex.RLock()
	gamePath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	if gamePath == "" {
		return
	}

	// 1. Осиротевший staging: процесс упал между RemoveAll(game) и
	// Rename(staging, game).
	staging := gamePath + ".staging"
	if _, err := os.Stat(staging); err == nil {
		if _, err := os.Stat(gamePath); os.IsNotExist(err) {
			app.appendLogToFile("restorePreservedModsOnStartup: restoring staging → game/mods")
			if err := os.Rename(staging, gamePath); err != nil {
				app.appendLogToFile(fmt.Sprintf(
					"restorePreservedModsOnStartup: rename staging: %v", err))
			}
		} else {
			// staging — недоделанная копия; при живом game/mods он не нужен
			app.appendLogToFile("restorePreservedModsOnStartup: removing stale staging")
			_ = os.RemoveAll(staging)
		}
	}

	// 2. preserved — обязательно вернуть в game/mods
	preserved := gamePath + ".preserved"
	if _, err := os.Stat(preserved); err == nil {
		app.appendLogToFile("restorePreservedModsOnStartup: returning preserved → game/mods")
		if err := app.restorePreservedAfterSwap(gamePath, preserved); err != nil {
			app.appendLogToFile(fmt.Sprintf(
				"restorePreservedModsOnStartup: restore preserved: %v", err))
		}
	}
}

// cleanupIgnoredFromProfiles удаляет копии ignored-папок из всех
// профилей (profiles/*/mods/<name>). Источник истины — game/mods/<name>
// с .smqignore; его не трогаем.
//
// Вызывается из checkProfileSyncOnStart (на старте) и из UI-действия
// Ignore folder (этап 3).
func (app *App) cleanupIgnoredFromProfiles() {
	app.cfgMutex.RLock()
	gamePath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	if gamePath == "" {
		return
	}
	ignored := collectIgnoredInDir(gamePath)
	if len(ignored) == 0 {
		return
	}
	profilesDir := app.profilesDir()
	entries, err := os.ReadDir(profilesDir)
	if err != nil {
		app.appendLogToFile(fmt.Sprintf("cleanupIgnoredFromProfiles: readdir: %v", err))
		return
	}
	removedCount := 0
	profilesAffected := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		profileMods := filepath.Join(profilesDir, e.Name(), "mods")
		profileChanged := false
		for _, name := range ignored {
			dst := filepath.Join(profileMods, name)
			if _, err := os.Stat(dst); err != nil {
				continue
			}
			if err := os.RemoveAll(dst); err != nil {
				app.appendLogToFile(fmt.Sprintf(
					"cleanupIgnoredFromProfiles: remove %q: %v", dst, err))
				continue
			}
			removedCount++
			profileChanged = true
		}
		if profileChanged {
			profilesAffected++
		}
	}
	if removedCount > 0 {
		app.appendLog(fmt.Sprintf(
			"Removed %d ignored folder(s) from %d profile(s); source kept in game/mods",
			removedCount, profilesAffected))
	}
}
