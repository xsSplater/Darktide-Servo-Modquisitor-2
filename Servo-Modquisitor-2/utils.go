// Servo-Modquisitor-2/utils.go
package main

import (
	"Servo-Modquisitor/checks"
	"Servo-Modquisitor/helpers"
	"Servo-Modquisitor/sorter"
	"archive/zip"
	"bufio"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	golocale "github.com/jeandeaual/go-locale"
)

// checkIncompatible проверяет, является ли мод несовместимым с любым
// другим установленным модом. Делегирует в checks.IsIncompatibleMod,
// который читает список пар под checksDataMutex — без гонки.
func (app *App) checkIncompatible(name string) bool {
	return checks.IsIncompatibleMod(name)
}

type GameVersion int

const (
	VersionUnknown GameVersion = iota
	VersionSteam
	VersionXbox
)

// PatcherType — состояние патчера игры. Реализация одна: SMQ сам патчит
// bundle_database.data (см. bundle_patch.go). PatcherLegacy убран:
// логика dtkit-patch теперь встроена в Go.
type PatcherType int

const (
	PatcherNone PatcherType = iota
	PatcherAutoPatch
)

var (
	errGameVersionUnknown  string
	errDarktideExeNotFound string
	errWineNotFound        string
	errXboxOnLinux         string
)

func SetLauncherMessages(verUnknown, exeNotFound, rootNotFound string) {
	errGameVersionUnknown = verUnknown
	errDarktideExeNotFound = exeNotFound
}

func SetLinuxLauncherMessages(wineNotFound, xboxOnLinux string) {
	errWineNotFound = wineNotFound
	errXboxOnLinux = xboxOnLinux
}

func detectGameVersion(gameRoot string) GameVersion {
	if _, err := os.Stat(filepath.Join(gameRoot, "content")); err == nil {
		return VersionXbox
	}
	if _, err := os.Stat(filepath.Join(gameRoot, "binaries")); err == nil {
		return VersionSteam
	}
	return VersionUnknown
}

func (app *App) makeCRTGradient(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	centerX, centerY := float64(w)/2, float64(h)/2
	maxDist := math.Sqrt(centerX*centerX + centerY*centerY)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx, dy := float64(x)-centerX, float64(y)-centerY
			dist := math.Sqrt(dx*dx+dy*dy) / maxDist
			t := math.Pow(dist, 1.5)
			g := uint8(200 - 180*t)
			b := uint8(30 - 25*t)
			if g < 20 {
				g = 20
			}
			if b < 5 {
				b = 5
			}
			img.Set(x, y, color.NRGBA{R: 0, G: g, B: b, A: 180})
		}
	}
	return img
}

// runAllChecks — обёртка для кнопки «Автосортировка» и Ctrl+T.
// Открывает mod_load_order.txt (если включена настройка
// ShowModListAfterSort) после завершения проверок.
func (app *App) runAllChecks() {
	app.runAllChecksInternal(true)
}

// runAllChecksInternal — сердце автосортировки.
//
// openFileAtEnd == false используется при запуске игры с включённой
// опцией «Автосортировка перед запуском»: пользователь хочет играть,
// а не читать файл, поэтому редактор по умолчанию не открываем даже
// если ShowModListAfterSort включён.
//
// Возвращает true, если все проверки прошли и можно продолжать
// (в частности, запустить игру). false — если пользователь отменил
// один из шагов (например, открыл страницу с отсутствующим
// required-модом и пошёл его качать).
func (app *App) runAllChecksInternal(openFileAtEnd bool) bool {
	app.appendLogToFile("// " + app.msg("log_start"))
	if app.mainWindow == nil || app.mainWindow.Canvas() == nil {
		app.appendLogToFile("runAllChecks: mainWindow not ready, aborting")
		return false
	}
	if !checks.CheckInstallation(app.mainWindow) {
		return false
	}
	checks.EnsureModLoadOrder(app.mainWindow)

	if !checks.CheckMalformed(app.mainWindow) {
		return false
	}
	if !checks.CheckEmptyFolders(app.mainWindow) {
		return false
	}

	// Один батч-диалог на все «удаляемые» проблемы:
	// obsolete + conflict + broken + missing.
	problems := app.collectAllProblems()
	if len(problems) > 0 {
		app.showBatchDialogSync(app.msg("problems_title"), problems, BatchModeDelete)
	} else {
		app.appendLog(app.msg("no_problems_found"))
	}

	// Зависимости — отдельно, там конструктивные действия
	// (enable required / open pages), не удаление.
	if !checks.CheckDependencies(app.mainWindow) {
		return false
	}

	// 1. Перечитываем состояние с диска — но ТОЛЬКО если в памяти
	// нет несохранённых изменений.
	//
	// Безусловный refreshModList здесь — источник плавающего бага:
	// CheckDependencies выше мог выключить мод (allMods[X].Active =
	// false, orderDirty = true), а refreshModList перечитывает
	// mod_load_order.txt, где мод ещё помечен активным, и затирает
	// только что сделанное переключение — вплоть до сброса
	// orderDirty. Мод снова попадает в активную сортировку.
	//
	// Guard !orderDirty сохраняет «подхват внешних правок»
	// (ручное редактирование mod_load_order.txt при отсутствии
	// pending-изменений) и при этом уважает in-memory изменения.
	//
	// DoAndWait, а не Do: activeNames ниже строятся из app.allMods,
	// и при отсутствии pending-изменений нам действительно нужно
	// дождаться, пока refreshModList применит свежий снимок с диска,
	// прежде чем его читать. Асинхронный Do здесь дал бы гонку
	// с RLock ниже (см. памятку: «DoAndWait — когда нужно
	// дождаться UI-обновления перед продолжением работы»).
	//
	// Внимание: refreshModList не вызывает fyne.Do/DoAndWait
	// внутри (проверено по всему call-tree: filterModList,
	// forceRefreshTable, pruneVersionCache,
	// updateTableBorder — прямые UI-вызовы, без обёрток).
	// Значит, вложенного DoAndWait не будет и deadlock-а тоже.
	if !app.orderDirty.Load() {
		fyne.DoAndWait(func() {
			app.refreshModList()
		})
	}

	// 2. Собираем активные моды для сортировки
	app.modsMutex.RLock()
	activeNames := []string{}
	notActive := make(map[string]bool)
	for _, mod := range app.allMods {
		// Системные моды (base, dmf, autopatch) загружаются игрой
		// автоматически и НЕ должны попадать в mod_load_order.txt —
		// игра выдаст ошибку. Раньше фильтр стоял только в ветке
		// notActive, а в activeNames системные просачивались
		// (refreshModList ставит им Active=true).
		if mod.IsSystem {
			continue
		}
		if mod.Active && checks.FolderExists(mod.Name) {
			activeNames = append(activeNames, mod.Name)
		} else if checks.FolderExists(mod.Name) {
			notActive[mod.Name] = true
		}
	}
	app.modsMutex.RUnlock()

	// Если активных модов нет — сортировать нечего, но игру
	// запускать можно: пользователь так настроил.
	if len(activeNames) == 0 {
		app.appendLog(app.msg("done"))
		return true
	}

	// Копируем язык под мьютексом
	app.cfgMutex.RLock()
	lang := app.cfg.Language
	app.cfgMutex.RUnlock()

	app.loadOrderMutex.Lock()

	dangling := sorter.CreateLoadOrderFromActive(activeNames, lang)

	// Дописываем неактивные моды в файл профиля
	profileOrderPath := filepath.Join(app.activeProfilePath(), "mods", FileNameLoadOrder)
	f, err := os.OpenFile(profileOrderPath, os.O_APPEND|os.O_WRONLY, 0644)
	if err == nil {
		existing := make(map[string]bool)
		data, _ := os.ReadFile(profileOrderPath)
		lines := strings.Split(string(data), "\n")
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "--") {
				existing[line] = true
			}
		}
		for name := range notActive {
			if !existing[name] {
				fmt.Fprintln(f, "-- "+name)
			}
		}
		f.Close()
	} else {
		app.appendLogToFile(fmt.Sprintf("Failed to open profile load order for append: %v", err))
	}

	app.syncLoadOrderToGameLocked()

	app.loadOrderMutex.Unlock()

	app.appendLog(app.msg("log_create_mlot"))
	app.appendLog(app.msg("log_mlot_created"))

	// Предупреждение о висячих зависимостях.
	//
	// CheckDependencies (до сортировки) уже показал диалог, но пользователь
	// мог нажать Skip — тогда мы продолжаем с проблемными зависимостями.
	// Здесь фиксируем это в логе, чтобы пользователь не забыл.
	if len(dangling) > 0 {
		app.appendLog(fmt.Sprintf(app.msg("sort_dangling_deps_header"), len(dangling)))
		for _, d := range dangling {
			depName := d.Dependent
			if entry := checks.GetModDBEntry(d.Dependent); entry != nil {
				if n := checks.PickLocalized(entry.Name, lang); n != "" {
					depName = n
				}
			}
			reqName := d.Required
			if entry := checks.GetModDBEntry(d.Required); entry != nil {
				if n := checks.PickLocalized(entry.Name, lang); n != "" {
					reqName = n
				}
			}
			app.appendLog(fmt.Sprintf(app.msg("sort_dangling_deps_line"), depName, reqName))
		}
		app.appendLogToFile(fmt.Sprintf(
			"sort: %d dangling dependency entries (folder names):", len(dangling)))
		for _, d := range dangling {
			app.appendLogToFile(fmt.Sprintf("  - %s requires %s", d.Dependent, d.Required))
		}
	}

	// Логируем финальный порядок для отладки.
	app.cfgMutex.RLock()
	modsPath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	data, err := os.ReadFile(filepath.Join(modsPath, FileNameLoadOrder))
	if err == nil {
		app.appendLogToFile("=== Final load order after sorting ===")
		scanner := bufio.NewScanner(strings.NewReader(string(data)))
		for scanner.Scan() {
			app.appendLogToFile(scanner.Text())
		}
		app.appendLogToFile("=== End of load order ===")
	} else {
		app.appendLogToFile(fmt.Sprintf(app.msg("log_failed_to_read_lo"), err))
	}
	app.appendLog(app.msg("done"))

	// Тихое обновление данных без изменения выделения и прокрутки.
	var savedMod string
	done := make(chan struct{})
	fyne.Do(func() {
		savedMod = app.selectedModName
		close(done)
	})
	<-done

	app.cfgMutex.RLock()
	showAfterSort := app.cfg.ShowModListAfterSort
	app.cfgMutex.RUnlock()

	fyne.Do(func() {
		app.refreshModList()
		app.forceRefreshTable()

		// Открываем файл только если функция вызвана как «кнопка
		// автосортировки», а не как предполётная проверка.
		if openFileAtEnd && showAfterSort {
			app.cfgMutex.RLock()
			absPath, _ := filepath.Abs(filepath.Join(app.cfg.ModsPath, FileNameLoadOrder))
			app.cfgMutex.RUnlock()
			if _, err := os.Stat(absPath); err == nil {
				go func() {
					if err := openFileWithDefaultApp(absPath); err != nil {
						app.appendLogToFile(fmt.Sprintf(app.msg("log_failed_open_file"), err))
					}
				}()
			}
		}

		app.restoreSelectedMod(savedMod)
	})

	return true
}

func (app *App) forceRefreshTable() {
	if app.modTable == nil {
		return
	}

	// Убеждаемся, что таблица получает актуальную длину.
	app.modTable.Length = func() (int, int) {
		return len(app.displayedMods), TableColumnCount
	}

	app.modTable.Refresh()

	// Обновляем соседние виджеты.
	if app.tableBorderContainer != nil {
		app.tableBorderContainer.Refresh()
	}
	if app.headerTable != nil {
		app.headerTable.Refresh()
	}
}

// restoreSelectedMod после обновления списка пытается выделить и прокрутить к ранее выбранному моду
func (app *App) restoreSelectedMod(savedModName string) {
	if savedModName == "" {
		return
	}
	// Даём время таблице перестроиться после refreshModList()
	time.AfterFunc(50*time.Millisecond, func() {
		fyne.Do(func() {
			if !app.focusModByName(savedModName, true) {
				app.clearFocus()
			}
		})
	})
}

// appendLogToFile пишет сообщение только в файл лога (на английском), без вывода в консоль
func (app *App) appendLogToFile(msg string) {
	if app.logFile == nil {
		return
	}
	app.logFileMu.Lock()
	defer app.logFileMu.Unlock()
	fmt.Fprintln(app.logFile, time.Now().Format(LogTimeFormat), msg)
}

// extractPatternFromFilename извлекает первое слово из имени файла (без расширения) и приводит к нижнему регистру.
// Используется для генерации nexus_file_pattern.
func extractPatternFromFilename(filename string) string {
	base := filepath.Base(filename)
	ext := filepath.Ext(base)
	if ext != "" {
		base = base[:len(base)-len(ext)]
	}
	// Если внутри base осталось что-то вроде ".zip-", удаляем это расширение
	// Простой вариант: убрать известные расширения архивов внутри строки
	for _, archiveExt := range []string{".zip", ".rar", ".7z"} {
		if idx := strings.Index(base, archiveExt+"-"); idx != -1 {
			base = base[:idx] + base[idx+len(archiveExt):]
			break
		}
	}
	parts := strings.Fields(base)
	if len(parts) == 0 {
		return ""
	}
	word := parts[0]

	// Проверяем, есть ли в слове разделитель, за которым следует версия
	for _, sep := range []string{"_", "-"} {
		if idx := strings.Index(word, sep); idx != -1 {
			suffix := word[idx+1:]
			if strings.ContainsAny(suffix, "0123456789") && (strings.Contains(suffix, ".") || len(suffix) > 0) {
				word = word[:idx]
				break
			}
		}
	}
	return strings.ToLower(word)
}

// copyFile копирует файл src в dst, перезаписывая существующий.
func copyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()
	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()
	_, err = io.Copy(dstFile, srcFile)
	return err
}

// logNexusError логирует ошибку работы с Nexus.
// Для 403 (Mod not available) выводит понятное сообщение.
// Если передан customMsg, используется оно вместо стандартного.
func (app *App) logNexusError(err error, modName string, customMsg ...string) {
	if err == nil {
		return
	}
	errMsg := err.Error()
	if strings.Contains(errMsg, "403") && strings.Contains(errMsg, "Mod not available") {
		if len(customMsg) > 0 && customMsg[0] != "" {
			app.appendLog(customMsg[0])
		} else {
			app.appendLog(fmt.Sprintf(app.msg("log_error_mod_not_available"), modName))
		}
	} else {
		app.appendLogToFile(fmt.Sprintf("Failed to process %s: %v", modName, err))
	}
}

// isSymlinkFolder проверяет, является ли папка мода симлинком.
func (app *App) isSymlinkFolder(modName string) bool {
	app.cfgMutex.RLock()
	modsPath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	modPath := filepath.Join(modsPath, modName)
	info, err := os.Lstat(modPath)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink != 0
}

func (app *App) fixHubHotkeyMenus() {
	app.cfgMutex.RLock()
	modsPath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	wrongFolder := filepath.Join(modsPath, "hub_hotkey_menus-main")
	correctFolder := filepath.Join(modsPath, "hub_hotkey_menus")
	if info, err := os.Stat(wrongFolder); err == nil && info.IsDir() {
		if _, err := os.Stat(correctFolder); os.IsNotExist(err) {
			if err := os.Rename(wrongFolder, correctFolder); err == nil {
				app.appendLogToFile(app.msg("log_fix_hub_hk_menus"))
			} else {
				app.appendLogToFile(fmt.Sprintf(app.msg("log_failed_fix_hub_hk_menus"), err))
			}
		}
	}
}

// detectPatcherTypeWithRoot определяет, есть ли у игры bundle-каталог
// с bundle_database.data — то есть можем ли мы её патчить.
//
// Раньше функция искала файлы сторонних патчеров (toggle_*.cmd,
// _dt_mod_autopatch.dll, dtkit-patch). Это было хрупко: пользователь
// мог удалить эти файлы, а патчер (DLL) оставался живым — SMQ терял
// способность понять, что игра вообще модифицируема.
//
// Теперь SMQ сам себе патчер (bundle_patch.go), и наличие
// bundle_database.data — единственное, что важно.
func detectPatcherTypeWithRoot(gameRoot string) PatcherType {
	if gameRoot == "" {
		return PatcherNone
	}
	dbPath := filepath.Join(gameRoot, "bundle", "bundle_database.data")
	if _, err := os.Stat(dbPath); err != nil {
		return PatcherNone
	}
	return PatcherAutoPatch
}

// isModsEnabledAutoPatch сообщает, включены ли моды.
//
// Источник истины зависит от наличия _dt_mod_autopatch.dll:
//   - DLL установлена  → флаг mods/DISABLE_AUTOPATCHER (его читает DLL);
//   - DLL не установлена → тег .patch_999 в bundle_database.data.
//
// Оба варианта собраны в IsModsEnabled (bundle_patch.go) — единая точка
// правды, чтобы UI и логика Toggle не разъезжались.
func isModsEnabledAutoPatch(gameRoot string) bool {
	return IsModsEnabled(gameRoot)
}

// closeApp безопасно закрывает главное окно и завершает программу.
// Вызывается и из UI (меню, OnClosed), и из фоновых горутин
// (initializePaths, setGamePaths) — поэтому Window.Close() обязан идти
// через fyne.Do.
//
// os.Exit(0) — после Close. Окно всё равно уничтожается драйвером
// асинхронно; для выхода процесса важен только Close(), который
// гарантирует корректное освобождение порта NXM.
func (app *App) closeApp() {
	app.nxm.Stop()
	// Не теряем отложенную запись кэша версий: debounce мог не
	// сработать, а мы сейчас завершим процесс через os.Exit.
	app.flushNexusVersionCache()
	if app.mainWindow != nil {
		fyne.Do(func() {
			app.mainWindow.Close()
		})
	}
	os.Exit(0)
}

// sanitizeFilename проверяет, что имя файла безопасно для сохранения в папку mods.
// Возвращает очищенное имя или ошибку.
var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

func sanitizeFilename(filename string) (string, error) {
	if filename == "" {
		return "", fmt.Errorf("empty filename")
	}
	normalized := strings.ReplaceAll(filename, "\\", "/")
	base := filepath.Base(normalized)

	if base == "." || base == ".." {
		return "", fmt.Errorf("invalid filename: %s", filename)
	}
	if filepath.IsAbs(base) {
		return "", fmt.Errorf("absolute path not allowed: %s", filename)
	}
	if strings.ContainsAny(base, "/\\") {
		return "", fmt.Errorf("filename contains path separators: %s", filename)
	}

	// Windows: имена с хвостовой точкой или пробелом молча обрезаются
	base = strings.TrimRight(base, ". ")
	if base == "" {
		return "", fmt.Errorf("filename becomes empty after trimming: %s", filename)
	}

	// Windows: зарезервированные имена (CON, NUL, COM1…)
	stem := strings.ToUpper(strings.TrimSuffix(base, filepath.Ext(base)))
	if windowsReservedNames[stem] {
		return "", fmt.Errorf("filename uses reserved Windows name: %s", filename)
	}

	return base, nil
}

// Управление настройками игры
func (app *App) createSettingsBackup() {
	settingsPath := app.getUserSettingsPath()
	if _, err := os.Stat(settingsPath); os.IsNotExist(err) {
		app.showInfoDialog(app.msg("error_title"), app.msg("settings_file_not_found"))
		return
	}

	// Путь к папке конфигурации программы (там же, где config.json)
	configDir := filepath.Dir(configFilePath())
	backupDir := filepath.Join(configDir, "backups", "user_settings")
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to create backup directory: %v", err))
		return
	}

	timestamp := time.Now().Format("20060102_150405")
	backupPath := filepath.Join(backupDir, fmt.Sprintf("user_settings_%s.config", timestamp))

	data, err := os.ReadFile(settingsPath)
	if err != nil {
		app.showInfoDialog(app.msg("error_title"), fmt.Sprintf("Failed to read settings: %v", err))
		return
	}
	if err := os.WriteFile(backupPath, data, 0644); err != nil {
		app.showInfoDialog(app.msg("error_title"), fmt.Sprintf("Failed to write backup: %v", err))
		return
	}
	app.appendLogToFile(fmt.Sprintf("Backup created: %s", backupPath))
}

// getUserSettingsPath возвращает путь к файлу настроек игры.
// Порядок поиска:
//  1. Windows: %APPDATA%\Fatshark\Darktide\user_settings.config
//     (работает и для Steam, и для Xbox — у обоих один и тот же путь).
//  2. Linux Proton: <steamapps>/compatdata/1361210/pfx/drive_c/users/steamuser/...
//     Перебираются все Steam-библиотеки (native, Flatpak, Snap, доп. диски).
//  3. Linux Wine (legacy): $HOME/.config/Fatshark/Darktide/user_settings.config.
//  4. Fallback: рядом с mods (если игра установлена рядом с программой).
func (app *App) getUserSettingsPath() string {
	// 1. Windows
	if appData := os.Getenv("APPDATA"); appData != "" {
		path := filepath.Join(appData, "Fatshark", "Darktide", "user_settings.config")
		if fileExists(path) {
			app.appendLogToFile(fmt.Sprintf("user_settings.config found (Windows): %s", path))
			return path
		}
	}

	// 2. Linux Proton
	if p := findProtonSettingsPath(); p != "" {
		app.appendLogToFile(fmt.Sprintf("user_settings.config found (Proton): %s", p))
		return p
	}

	// 3. Linux Wine legacy
	if home := os.Getenv("HOME"); home != "" {
		path := filepath.Join(home, ".config", "Fatshark", "Darktide", "user_settings.config")
		if fileExists(path) {
			app.appendLogToFile(fmt.Sprintf("user_settings.config found (Wine legacy): %s", path))
			return path
		}
	}

	// 4. Fallback — путь, которого, скорее всего, нет. Возвращаем
	// его для консистентности: вызывающий код покажет «файл не найден».
	app.cfgMutex.RLock()
	modsPath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	fallback := filepath.Join(modsPath, "..", "user_settings.config")
	app.appendLogToFile(fmt.Sprintf("user_settings.config not found, fallback: %s", fallback))
	return fallback
}

// getProgramTempDir возвращает путь к временной папке внутри директории программы.
func (app *App) getProgramTempDir() string {
	exe, err := os.Executable()
	if err != nil {
		return os.TempDir()
	}
	dir := filepath.Dir(exe)
	tempDir := filepath.Join(dir, "temp_extract")
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		return os.TempDir()
	}
	return tempDir
}

// cleanProgramTempDirs удаляет временные папки, созданные программой.
func cleanProgramTempDirs() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Dir(exe)
	tempDir := filepath.Join(dir, "temp_extract")
	if _, err := os.Stat(tempDir); err == nil {
		_ = os.RemoveAll(tempDir)
	}
}

// ensureDir создаёт папку по указанному пути, удаляя или переименовывая файлы, мешающие созданию папок.
// Защищает .mod файлы от удаления. Добавлены повторные попытки при блокировке.
func (app *App) ensureDir(path string) error {
	// Проверяем, существует ли путь
	info, err := os.Stat(path)
	if err == nil && info.IsDir() {
		return nil
	}
	if err == nil && !info.IsDir() {
		// Это файл, мешающий созданию папки
		if strings.HasSuffix(strings.ToLower(path), ".mod") {
			return fmt.Errorf("cannot remove .mod file %s", path)
		}
		// Пытаемся удалить или переименовать файл с повторными попытками
		for attempt := 0; attempt < 5; attempt++ {
			// Пытаемся удалить
			if removeErr := os.Remove(path); removeErr == nil {
				break // успешно удалили
			} else if attempt == 4 {
				// Последняя попытка: пытаемся переименовать
				newPath := path + ".old"
				if renameErr := os.Rename(path, newPath); renameErr != nil {
					return fmt.Errorf("cannot remove or rename file %s: %w", path, renameErr)
				}
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// Рекурсивно обрабатываем родителя
	parent := filepath.Dir(path)
	if parent != path {
		if err := app.ensureDir(parent); err != nil {
			return err
		}
	}
	return os.MkdirAll(path, 0755)
}

// removeModFromCache удаляет запись о моде из кэша версий активного
// профиля и сохраняет обновлённый файл.
func (app *App) removeModFromCache(modName string) {
	if !app.versionCache.RemoveByFolder(modName) {
		return // нет записи в кэше
	}
	app.saveNexusVersionCache()
	app.appendLogToFile(fmt.Sprintf("Removed cache entry for mod: %s", modName))
}

// pruneVersionCache удаляет мёртвые и дублирующиеся записи из кэша
// версий. Логика вынесена в VersionCache.Prune.
func (app *App) pruneVersionCache() {
	app.modsMutex.RLock()
	existing := make(map[string]bool)
	for _, mod := range app.allMods {
		existing[mod.Name] = true
	}
	// Защищаем системные моды, даже если они скрыты
	existing["base"] = true
	existing["dmf"] = true
	existing["autopatch"] = true

	existing["Program"] = true
	existing["Sorting Rules"] = true

	app.modsMutex.RUnlock()

	// 1a. Guard от «пустого мира». Если existing пуст — это почти
	// наверняка временная аномалия: папка mods не прочиталась,
	// checks.GetModsInfo вернул пусто, гонка на старте. Раньше
	// Prune в этом случае сносил ВСЕ записи (нечего сохранять —
	// значит, всё stale), и файл на диске перезаписывался пустым.
	//
	// Правильное поведение: пропустить prune и написать в лог.
	// Если пользователь действительно удалил все моды, он сделает
	// это явно, и в следующий раз allMods будет непуст (моды
	// из load order станут MissingFolder, но в allMods попадут).
	if len(existing) == 0 {
		app.appendLogToFile("pruneVersionCache: skip, mod list is empty")
		return
	}

	// 2. Prune.
	removed := app.versionCache.Prune(existing)

	// 3. Сохраняем только если что-то удалилось.
	if removed > 0 {
		app.saveNexusVersionCache()
		app.appendLogToFile(fmt.Sprintf("Pruned %d duplicate/stale entries from version cache.", removed))
	}
}

// createZipArchive создаёт zip-архив из папки src в файл dst.
func (app *App) createZipArchive(src, dst string) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()

	zipWriter := zip.NewWriter(f)
	defer zipWriter.Close()

	baseDir := filepath.Base(src)

	// Своя рекурсивная функция вместо filepath.Walk.
	// Отличие: мы САМИ разрешаем симлинки и идём внутрь целевой папки.
	// depth — защита от циклов (A → B → A).
	var walk func(dir, relBase string, depth int) error
	walk = func(dir, relBase string, depth int) error {
		if depth > 64 {
			app.appendLogToFile(fmt.Sprintf(
				"zip: depth limit reached at %s, possible symlink loop", dir))
			return nil
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			app.appendLogToFile(fmt.Sprintf("zip: readdir %s: %v", dir, err))
			return nil
		}

		for _, e := range entries {
			name := e.Name()
			fullPath := filepath.Join(dir, name)
			relPath := filepath.Join(relBase, name)
			zipPath := filepath.ToSlash(filepath.Join(baseDir, relPath))

			info, err := os.Lstat(fullPath)
			if err != nil {
				app.appendLogToFile(fmt.Sprintf("zip: lstat %s: %v", fullPath, err))
				continue
			}

			// Симлинк → разрешаем и обрабатываем как обычный файл/папку.
			if info.Mode()&os.ModeSymlink != 0 {
				resolved, err := os.Stat(fullPath)
				if err != nil {
					app.appendLogToFile(fmt.Sprintf(
						"zip: broken symlink %s -> %s: %v",
						fullPath, readlinkSafe(fullPath), err))
					continue
				}
				info = resolved
			}

			if info.IsDir() {
				header := &zip.FileHeader{Name: zipPath + "/", Method: zip.Store}
				header.SetMode(os.ModeDir | 0755)
				if _, err := zipWriter.CreateHeader(header); err != nil {
					return err
				}
				if err := walk(fullPath, relPath, depth+1); err != nil {
					return err
				}
				continue
			}

			// Обычный файл.
			header, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			header.Name = zipPath
			header.Method = zip.Deflate
			w, err := zipWriter.CreateHeader(header)
			if err != nil {
				return err
			}
			file, err := os.Open(fullPath)
			if err != nil {
				app.appendLogToFile(fmt.Sprintf("zip: open %s: %v", fullPath, err))
				continue
			}
			_, copyErr := io.Copy(w, file)
			file.Close()
			if copyErr != nil {
				return copyErr
			}
		}
		return nil
	}

	return walk(src, "", 0)
}

// readlinkSafe — маленький хелпер для лога, чтобы не паниковать
// на битых симлинках.
func readlinkSafe(path string) string {
	t, err := os.Readlink(path)
	if err != nil {
		return "?"
	}
	return t
}

// extractZipArchive распаковывает zip-архив в папку dst с защитой от path traversal.
func (app *App) extractZipArchive(src, dst string) error {
	return app.extractZipWithSTARRY(src, dst)
}

// isVersionToken проверяет, что строка выглядит как часть версии (содержит точку или букву, не является датой).
func isVersionToken(s string) bool {
	if s == "" {
		return false
	}
	// Если это дата с T или дефисами (YYYY-MM-DD), не считаем версией
	if strings.Contains(s, "T") || strings.Contains(s, "-") && len(s) >= 8 && isNumeric(strings.ReplaceAll(s, "-", "")) {
		return false
	}
	// Содержит точку и состоит из цифр, букв и точек
	if strings.Contains(s, ".") {
		for _, ch := range s {
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '.') {
				return false
			}
		}
		return true
	}
	// Просто число - тоже может быть версией (например, "1")
	if isNumeric(s) {
		return true
	}
	return false
}

// isDateToken проверяет, является ли токен датой (8 цифр или YYYY-MM-DD или содержит T)
func isDateToken(s string) bool {
	if strings.Contains(s, "T") {
		return true
	}
	if len(s) == 8 && isNumeric(s) {
		return true
	}
	if len(s) == 10 && strings.Contains(s, "-") {
		parts := strings.Split(s, "-")
		if len(parts) == 3 && len(parts[0]) == 4 && len(parts[1]) == 2 && len(parts[2]) == 2 &&
			isNumeric(parts[0]) && isNumeric(parts[1]) && isNumeric(parts[2]) {
			return true
		}
	}
	return false
}

func extractVersionAndModIDFromFilename(filename string) (modID int, version string, ok bool) {
	name := filepath.Base(filename)
	ext := filepath.Ext(name)
	if ext != "" {
		// Расширение файла — только если после точки есть хотя бы одна буква
		// или если это известное расширение (.zip, .rar, .7z, .mod).
		extLower := strings.ToLower(ext)
		knownExt := extLower == ".zip" || extLower == ".rar" ||
			extLower == ".7z" || extLower == ".mod"
		if knownExt {
			name = strings.TrimSuffix(name, ext)
		}
	}

	// Пробельный формат (пробуем сначала)
	parts := strings.Fields(name)
	var idIdx = -1
	for i, p := range parts {
		if isNumeric(p) {
			id, err := strconv.Atoi(p)
			if err == nil && id > 0 && id < MaxModsID_less {
				idIdx = i
				break
			}
		}
	}
	if idIdx != -1 {
		modID, _ = strconv.Atoi(parts[idIdx])

		// Если после ID нет токенов → версия отсутствует
		if idIdx+1 >= len(parts) {
			return 0, "", false
		}

		// Собираем токены после ID, пока они являются версионными
		var verParts []string
		for i := idIdx + 1; i < len(parts); i++ {
			token := parts[i]
			if isDateToken(token) {
				break
			}
			if isVersionToken(token) {
				verParts = append(verParts, token)
			} else {
				break
			}
		}

		if len(verParts) > 0 {
			version = strings.Join(verParts, ".")
			ok = true
			return
		}

		// Если первый токен после ID — дата → версия неизвестна
		if idIdx+1 < len(parts) && isDateToken(parts[idIdx+1]) {
			return modID, "unknown", true
		}

		// В остальных случаях версия неизвестна
		return modID, "unknown", true
	}

	// Дефисный формат (если пробельный не сработал)
	if strings.Contains(name, "-") {
		parts := strings.Split(name, "-")
		var idIdx, tsIdx = -1, -1
		for i, p := range parts {
			if isNumeric(p) {
				id, err := strconv.Atoi(p)
				if err == nil && id > 0 && id < MaxModsID_less {
					idIdx = i
				}
			}
			if len(p) == 10 && isNumeric(p) {
				tsIdx = i
			}
		}
		if idIdx != -1 && tsIdx != -1 && idIdx < tsIdx {
			modID, _ = strconv.Atoi(parts[idIdx])
			var verParts []string
			for i := idIdx + 1; i < tsIdx; i++ {
				verParts = append(verParts, parts[i])
			}
			if len(verParts) > 0 {
				version = strings.Join(verParts, ".")
				ok = true
				return
			}
			return modID, "unknown", true
		}
		if idIdx != -1 {
			modID, _ = strconv.Atoi(parts[idIdx])
			var verParts []string
			for i := idIdx + 1; i < len(parts); i++ {
				verParts = append(verParts, parts[i])
			}
			if len(verParts) > 0 {
				version = strings.Join(verParts, ".")
				ok = true
				return
			}
			return modID, "unknown", true
		}
	}

	return 0, "", false
}

// compareVersions сравнивает две семантические версии (например, "1.9.0" и "1.9.5").
func compareVersions(v1, v2 string) int {
	if v1 == "" || v2 == "" {
		return 0
	}
	main1, pre1 := splitPrerelease(v1)
	main2, pre2 := splitPrerelease(v2)

	parts1 := strings.Split(main1, ".")
	parts2 := strings.Split(main2, ".")
	maxLen := len(parts1)
	if len(parts2) > maxLen {
		maxLen = len(parts2)
	}
	for i := 0; i < maxLen; i++ {
		p1 := getPart(parts1, i)
		p2 := getPart(parts2, i)
		n1, s1 := splitNumericSuffix(p1)
		n2, s2 := splitNumericSuffix(p2)
		if n1 != n2 {
			if n1 < n2 {
				return -1
			}
			return 1
		}
		// Числа в позиции совпали — сравниваем буквенный суффикс
		// ("NE", "rc1", "beta" и т.п.). Это нужно для вариантов вроде
		// "3.3.0NE" vs "3.3.1NE": раньше strconv.Atoi("1NE") давал 0,
		// и версии считались равными, из-за чего обновления не приходили.
		if s1 != s2 {
			if s1 < s2 {
				return -1
			}
			return 1
		}
	}
	if pre1 == "" && pre2 == "" {
		return 0
	}
	if pre1 == "" {
		return 1
	}
	if pre2 == "" {
		return -1
	}
	return strings.Compare(pre1, pre2)
}

// splitNumericSuffix разбивает часть версии на числовой префикс и буквенный
// суффикс: "1NE" -> (1, "NE"), "0" -> (0, ""), "3" -> (3, "").
func splitNumericSuffix(s string) (int, string) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, _ := strconv.Atoi(s[:i])
	return n, s[i:]
}

func splitPrerelease(v string) (main, pre string) {
	for _, sep := range []string{"-", "+"} {
		if idx := strings.Index(v, sep); idx != -1 {
			return v[:idx], v[idx+1:]
		}
	}
	return v, ""
}

func getPart(parts []string, i int) string {
	if i < len(parts) {
		return parts[i]
	}
	return "0"
}

// / systemLocale возвращает предпочтительную системную локаль в формате
// BCP 47 ("ru-RU", "en-US", "zh-Hans-CN"). Пустая строка — если
// определить не удалось или библиотека вернула ошибку.
//
// go-locale — тот же пакет, что использует Fyne внутри updateLocalizer.
// Отдельный вызов безопасен: он просто читает env/системные API, ничего
// не кэширует между вызовами.
func systemLocale() string {
	locales, err := golocale.GetLocales()
	if err != nil || len(locales) == 0 {
		return ""
	}
	return locales[0]
}

// mapSystemLocaleToSupported пытается сопоставить системную локаль
// (например, "ru-RU", "en_US", "zh-Hans-CN") с одним из кодов,
// поддерживаемых приложением. Возвращает "" если совпадения нет —
// вызывающий оставит текущий выбор.
//
// Формат входа: BCP 47 ("ru-RU") или POSIX ("ru_RU"). Оба варианта
// нормализуются к нижнему регистру с дефисом.
func mapSystemLocaleToSupported(locale string) string {
	if locale == "" {
		return ""
	}
	s := strings.ToLower(locale)
	s = strings.ReplaceAll(s, "_", "-")

	parts := strings.Split(s, "-")
	if len(parts) == 0 {
		return ""
	}
	base := parts[0]

	// Особые случаи: регион/скрипт значим.
	switch base {
	case "pt":
		return "pt-br"
	case "zh":
		if len(parts) > 1 {
			switch parts[1] {
			case "hans", "cn", "sg":
				return "zh-hans"
			case "hant", "tw", "hk", "mo":
				return "zh-hant"
			}
		}
		return "zh-hans" // fallback
	}

	switch base {
	case "en", "ru", "de", "es", "fr", "it", "ja", "ko", "pl":
		return base
	}
	return ""
}

// waitFor периодически опрашивает cond до true или таймаута.
// Возвращает true, если cond стал true, false если таймаут.
func waitFor(cond func() bool, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return cond()
}

// openPathInFileManager открывает папку в системном файловом менеджере.
//
// На Linux одного xdg-open недостаточно: он может не найти обработчик
// (минимальные DE, отсутствие файлового менеджера, поломанный
// mimeapps.list) и молча упасть — тогда пользователь видит «ничего не
// происходит» без единой строчки в логе. Перебираем несколько
// бэкендов и логируем каждый провал, чтобы при разборе проблем было
// видно, что именно не сработало.
func (app *App) openPathInFileManager(path string) {
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		app.appendLogToFile(fmt.Sprintf(
			"openPathInFileManager: path not found %q: %v", path, err))
		return
	}

	switch runtime.GOOS {
	case "windows":
		cmd := exec.Command("explorer", path)
		if err := cmd.Start(); err != nil {
			app.appendLogToFile(fmt.Sprintf(
				"explorer failed for %q: %v", path, err))
		}
		return

	case "linux":
		candidates := [][]string{
			{"xdg-open", path},
			{"gio", "open", path},
			{"kde-open5", path},
			{"kde-open", path},
			{"exo-open", path},
			{"nautilus", path},
			{"dolphin", path},
			{"thunar", path},
			{"pcmanfm", path},
		}
		for _, c := range candidates {
			bin, err := exec.LookPath(c[0])
			if err != nil {
				continue // утилита не установлена, пробуем следующую
			}
			cmd := exec.Command(bin, c[1:]...)
			if err := cmd.Start(); err != nil {
				app.appendLogToFile(fmt.Sprintf(
					"%s failed for %q: %v", c[0], path, err))
				continue
			}
			// Start() вернул nil — exec прошёл. Не ждём Wait:
			// xdg-open / gio отдают процесс менеджеру и завершаются сами.
			app.appendLogToFile(fmt.Sprintf("Opened %q via %s", path, c[0]))

			// Фоновый Wait, чтобы собрать зомби и увидеть ненулевой exit.
			go func(name string, cmd *exec.Cmd) {
				if err := cmd.Wait(); err != nil {
					app.appendLogToFile(fmt.Sprintf(
						"%s exited for %q: %v", name, path, err))
				}
			}(c[0], cmd)
			return
		}
		app.appendLog(fmt.Sprintf(
			"Could not open %q: no file manager backend found", path))

	default:
		if err := exec.Command("open", path).Start(); err != nil {
			app.appendLogToFile(fmt.Sprintf("open failed for %q: %v", path, err))
		}
	}
}

// applyAMLWarningState синхронизирует визуальное состояние UI
// с флагом amlDetected:
//
//   - текст и тултипы кнопок Save / Autosort;
//   - постоянную жёлтую рамку вокруг таблицы;
//   - постоянную жёлтую рамку вокруг Save и Autosort.
//
// Вызывается безусловно из refreshModList, а не только при смене
// флага: при первом запуске, если AML уже был, wasAML был false,
// и старый код не применял ни текст, ни рамки до перезапуска.
func (app *App) applyAMLWarningState() {
	aml := app.amlDetected.Load()

	// Логируем переход состояния, а не каждый вызов.

	prev := app.amlWarnedLastState.Swap(aml)
	if aml && !prev {
		app.appendLog(app.msg("log_aml_detected_warning"))

		app.cfgMutex.RLock()
		suppress := app.cfg.SuppressAMLWarning
		app.cfgMutex.RUnlock()

		if !suppress && app.mainWindow != nil {
			app.showChoiceDialogAsync(
				app.mainWindow,
				app.msg("aml_detected_title"),
				app.msg("aml_detected_warning"),
				func(choice int) {
					switch choice {
					case 0: // Открыть страницу DML
						if u, err := url.Parse(DarktideModDML); err == nil {
							app.myApp.OpenURL(u)
						}
					case 2: // Больше не показывать
						app.cfgMutex.Lock()
						app.cfg.SuppressAMLWarning = true
						app.cfgMutex.Unlock()
						app.saveConfigSafe()
					}
				},
				app.msg("btn_open_dml_page"),
				app.msg("btn_continue"),
				app.msg("btn_dont_show_again"),
			)
		}
	} else if !aml && prev {
		app.appendLog(app.msg("log_aml_removed_info"))
	}

	if aml {
		app.btnSaveOrder.SetText(app.msg("btn_save_order_aml"))
		app.btnSortChecks.SetText(app.msg("btn_sort_checks_aml"))
		app.btnSaveOrder.SetToolTip(app.msg("aml_save_warning_tooltip"))
		app.btnSortChecks.SetToolTip(app.msg("aml_sort_warning_tooltip"))
	} else {
		app.btnSaveOrder.SetText(app.msg("btn_save_order"))
		app.btnSortChecks.SetText(app.msg("btn_sort_checks"))
		app.btnSaveOrder.SetToolTip(app.msg("btn_save_order_tooltip"))
		app.btnSortChecks.SetToolTip(app.msg("btn_sort_checks_tooltip"))
	}

	// Рамка вокруг таблицы. Показ/скрытие — идемпотентно.
	if app.amlTableBorder != nil {
		if aml {
			app.amlTableBorder.Show()
		} else {
			app.amlTableBorder.Hide()
		}
		app.amlTableBorder.Refresh()
	}

	// Рамка вокруг кнопок. SetWarningFrame сам вызывает Refresh,
	// если значение изменилось — лишних перерисовок не будет.
	if app.btnSaveOrder != nil {
		app.btnSaveOrder.SetWarningFrame(aml)
	}
	if app.btnSortChecks != nil {
		app.btnSortChecks.SetWarningFrame(aml)
	}
}

// getIconForButton пытается подобрать кастомную иконку для стандартных
// кнопок диалогов по их локализованному тексту.
func (app *App) getIconForButton(text string) fyne.Resource {
	switch text {
	case app.msg("btn_yes"), app.msg("btn_ok"), app.msg("btn_confirm"), app.msg("btn_continue"):
		return app.loadIconResource("ok", "assets/buttons/checked_box.png")
	case app.msg("btn_no"), app.msg("btn_cancel"), app.msg("btn_close"), app.msg("theme_editor_btn_close"):
		return app.loadIconResource("cancel", "assets/buttons/x_.png")
	case app.msg("btn_save"), app.msg("btn_save_and_refresh"):
		return app.loadIconResource("save", "assets/buttons/save.png")
	case app.msg("btn_delete"), app.msg("btn_remove"), app.msg("delete_broken"), app.msg("delete_obsolete"), app.msg("delete_empty"), app.msg("delete_first"), app.msg("delete_second"), app.msg("delete_dependent"):
		return app.loadIconResource("trash", "assets/buttons/trashcan_red.png")
	case app.msg("btn_install"), app.msg("install_collection_current_profile"):
		return app.loadIconResource("add", "assets/buttons/add.png")
	case app.msg("btn_update_mod"), app.msg("btn_update_mods"), app.msg("btn_update_selected"), app.msg("btn_update"):
		return app.loadIconResource("update", "assets/buttons/upd_download_blue.png")
	case app.msg("btn_refresh"), app.msg("btn_refresh_anyway"):
		return app.loadIconResource("refresh", "assets/buttons/refresh.png")
	case app.msg("btn_open_steam_guide"), app.msg("btn_open_nexus_for_mod"), app.msg("btn_open_dml_page"), app.msg("btn_open_nexus"):
		return app.loadIconResource("nexus", "assets/buttons/nexus_orange.png")
	case app.msg("open_mods_folder"), app.msg("open_mod_folder"):
		return app.loadIconResource("folder", "assets/buttons/folder_open.png")
	case app.msg("skip"), app.msg("btn_skip"):
		return app.loadIconResource("skip", "assets/buttons/skip.png")
	}
	return nil
}

// appendVariantSuffix добавляет суффикс установленного варианта
// к базовому имени, если в кэше профиля для этого мода он есть.
// Используется и modDisplayName, и refreshModList.
func (app *App) appendVariantSuffix(baseName, folder, urlStr string) string {
	if urlStr == "" || baseName == "" {
		return baseName
	}
	modID := helpers.ExtractModIDFromURL(urlStr)
	if modID == 0 {
		return baseName
	}
	cacheKey := fmt.Sprintf("%d:%s", modID, folder)
	if info, ok := app.getCachedVersion(cacheKey); ok && info.VariantName != "" {
		if !strings.Contains(strings.ToLower(baseName), strings.ToLower(info.VariantName)) {
			return strings.TrimSpace(baseName + " " + info.VariantName)
		}
	}
	return baseName
}
