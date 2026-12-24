// Servo-Modquisitor-2/dev_ignore.go
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"fyne.io/fyne/v2"
)

// ignoreModFolder помечает папку мода маркером .smqignore.
//
// Действия:
//  1. Создаёт <game/mods/folder>/.smqignore
//  2. Убирает копию папки из всех профилей (cleanupIgnoredFromProfiles)
//  3. Пересобирает mod list — теперь папка уйдёт из allMods в ignoredMods
//  4. В фоне: сохраняет load order (папка исчезнет из mod_load_order.txt)
//     и пересчитывает сигнатуру профиля
//
// Вызывать из UI-потока (контекстное меню ПКМ).
func (app *App) ignoreModFolder(folder string) {
	if folder == "" {
		return
	}
	app.cfgMutex.RLock()
	gamePath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	if gamePath == "" {
		return
	}

	folderPath := filepath.Join(gamePath, folder)
	info, err := os.Stat(folderPath)
	if err != nil || !info.IsDir() {
		app.appendLogToFile(fmt.Sprintf("ignoreModFolder: %q not found", folder))
		return
	}

	marker := filepath.Join(folderPath, ".smqignore")
	if err := os.WriteFile(marker,
		[]byte("# Ignored by Servo-Modquisitor\n"), 0644); err != nil {
		app.appendLog(fmt.Sprintf("ignoreModFolder: write marker: %v", err))
		return
	}
	app.appendLog(fmt.Sprintf("Folder marked as ignored: %s", folder))

	// Убираем копию из всех профилей — источник остаётся в game/mods.
	app.cleanupIgnoredFromProfiles()

	// Пересобираем список: папка уйдёт из allMods в ignoredMods (в Dev Mode).
	app.refreshModList()

	// В фоне сохраняем load order и сигнатуру. saveCurrentOrder берёт
	// loadOrderMutex — поэтому в горутине, чтобы не блокировать UI.
	go func() {
		app.saveCurrentOrder()
		app.updateProfileSyncSignature()
		fyne.Do(func() {
			app.appendLog(fmt.Sprintf(
				"Ignored folder removed from load order: %s", folder))
		})
	}()
}

// unignoreModFolder снимает маркер .smqignore с папки.
// Папка возвращается в обычный список (может стать Broken, если нет .mod).
//
// Вызывать из UI-потока (контекстное меню ПКМ).
func (app *App) unignoreModFolder(folder string) {
	if folder == "" {
		return
	}
	app.cfgMutex.RLock()
	gamePath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	if gamePath == "" {
		return
	}

	marker := filepath.Join(gamePath, folder, ".smqignore")
	if err := os.Remove(marker); err != nil {
		app.appendLogToFile(fmt.Sprintf(
			"unignoreModFolder: remove marker for %q: %v", folder, err))
		return
	}
	app.appendLog(fmt.Sprintf("Folder no longer ignored: %s", folder))
	app.refreshModList()
}
