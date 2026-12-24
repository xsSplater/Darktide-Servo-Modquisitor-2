// Servo-Modquisitor-2/disk_search.go
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// GameSearchResult содержит результат поиска
type GameSearchResult struct {
	Path    string
	Success bool
}

// normalizeGameDirName приводит имя каталога к каноническому виду:
// только строчные латинские буквы и цифры. Это позволяет сравнивать
// разные варианты написания папки игры:
//
//	"Warhammer 40,000 DARKTIDE"   -> "warhammer40000darktide"  (Steam)
//	"Warhammer 40,000- Darktide"  -> "warhammer40000darktide"  (Xbox / Game Pass)
//	"Warhammer 40,000 Darktide"   -> "warhammer40000darktide"
//	"Warhammer 40,000: Darktide"  -> "warhammer40000darktide"
func normalizeGameDirName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isGameDirName сообщает, похоже ли имя каталога на папку установки Darktide.
func isGameDirName(name string) bool {
	n := normalizeGameDirName(name)
	return n == "warhammer40000darktide" || n == "darktide"
}

// gameDirLooksValid проверяет, что внутри каталога-кандидата есть
// характерные для игры подпапки ("binaries" / "content") без учёта регистра.
// На Linux "Content" и "content" — разные каталоги, а Xbox-версия
// использует именно "Content".
func gameDirLooksValid(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n := strings.ToLower(e.Name())
		if n == "binaries" || n == "content" {
			return true
		}
	}
	return false
}

// getSearchRoots возвращает список корневых путей для поиска (диски на Windows, корневые каталоги на Linux)
func getSearchRoots() []string {
	if runtime.GOOS == "windows" {
		var drives []string
		for _, drive := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
			path := string(drive) + ":\\"
			if _, err := os.Stat(path); err == nil {
				drives = append(drives, path)
			}
		}
		return drives
	}
	// Linux / Unix
	var roots []string
	for _, p := range []string{"/", "/home", "/mnt", "/media", "/run/media"} {
		if _, err := os.Stat(p); err == nil {
			roots = append(roots, p)
		}
	}
	return roots
}

// showDiskSearchDialog показывает диалог выбора корневых путей и запускает поиск
func (app *App) showDiskSearchDialog() chan GameSearchResult {
	resultChan := make(chan GameSearchResult, 1)

	roots := getSearchRoots()

	// Чекбоксы для корневых путей (в одну строку с переносом, максимум 4 колонки)
	var checkboxes []fyne.CanvasObject
	for _, r := range roots {
		cb := widget.NewCheck(r, nil)
		cb.SetChecked(true)
		checkboxes = append(checkboxes, cb)
	}

	// Определяем количество колонок: не более 4, если больше - 4
	cols := len(checkboxes)
	if cols > 4 {
		cols = 4
	} else if cols == 0 {
		cols = 1
	}
	grid := container.NewGridWithColumns(cols, checkboxes...)

	// Заголовок
	labelText := app.msg("disk_search_label")
	if runtime.GOOS != "windows" {
		labelText = app.msg("disk_search_label_linux")
	}
	label := widget.NewLabelWithStyle(labelText, fyne.TextAlignCenter, fyne.TextStyle{Bold: true})

	// Прогресс и статус.
	// Используем ProgressBarInfinite: общее число папок заранее
	// неизвестно (обход дерева без предварительной оценки). Обычный
	// ProgressBar с SetValue(current/total) не давал никакой обратной
	// связи — total всегда приходил 0, и бар стоял мёртвым. Анимированный
	// индикатор показывает «идёт работа», а конкретика (сколько папок
	// проверено) — в statusLabel.
	progress := widget.NewProgressBarInfinite()
	progress.Hide()
	statusLabel := widget.NewLabel(app.msg("disk_search_status_ready"))
	statusLabel.Alignment = fyne.TextAlignCenter
	statusLabel.Wrapping = fyne.TextWrapWord

	// Кнопки
	searchBtn := widget.NewButtonWithIcon(app.msg("disk_search_btn_start"), theme.SearchIcon(), nil)
	searchBtn.Importance = widget.HighImportance
	manualBtn := widget.NewButtonWithIcon(app.msg("disk_search_btn_manual"), theme.FolderOpenIcon(), nil)
	cancelBtn := widget.NewButton(app.msg("btn_cancel"), nil)

	var popUp *widget.PopUp
	content := container.NewVBox(
		container.NewPadded(
			container.NewVBox(
				label,
				grid,
				widget.NewSeparator(),
				statusLabel,
				progress,
				container.NewHBox(
					container.NewCenter(searchBtn),
					container.NewCenter(manualBtn),
					container.NewCenter(cancelBtn),
				),
			),
		),
	)

	fyne.Do(func() {
		popUp = widget.NewModalPopUp(content, app.mainWindow.Canvas())
		popUp.Resize(fyne.NewSize(DialogMinWidth, DialogMinHeight200))
		popUp.Show()
	})

	// Переменные для управления поиском
	var cancelCtx context.Context
	var cancelFunc context.CancelFunc
	var searchRunning bool
	var mu sync.Mutex

	updateStatus := func(text string) {
		fyne.Do(func() { statusLabel.SetText(text) })
	}

	searchBtn.OnTapped = func() {
		mu.Lock()
		if searchRunning {
			if cancelFunc != nil {
				cancelFunc()
			}
			searchBtn.SetText(app.msg("disk_search_btn_start"))
			searchRunning = false
			mu.Unlock()
			return
		}
		searchRunning = true
		mu.Unlock()

		// Собираем выбранные корни
		var selected []string
		for _, obj := range checkboxes {
			if cb, ok := obj.(*widget.Check); ok && cb.Checked {
				selected = append(selected, cb.Text)
			}
		}
		if len(selected) == 0 {
			updateStatus(app.msg("disk_search_status_no_selection"))
			mu.Lock()
			searchRunning = false
			mu.Unlock()
			return
		}

		searchBtn.SetText(app.msg("disk_search_btn_stop"))
		progress.Show()
		progress.Start()
		updateStatus(fmt.Sprintf(app.msg("disk_search_status_searching"), 0))

		cancelCtx, cancelFunc = context.WithCancel(context.Background())

		go func() {
			defer func() {
				mu.Lock()
				searchRunning = false
				mu.Unlock()
				fyne.Do(func() {
					searchBtn.SetText(app.msg("disk_search_btn_start"))
					progress.Stop()
					progress.Hide()
				})
			}()

			found, err := app.searchGameOnDrives(selected, cancelCtx, func(checked int, _ int, _ string) {
				// Общее число неизвестно — прогресс-бар анимируется сам,
				// а тут только обновляем счётчик в статусе. 100 — разумная
				// частота: statusLabel.SetText дёргается реже, чем каждую
				// проверенную папку, но достаточно часто, чтобы видеть
				// движение при больших дисках.
				if checked%100 == 0 {
					updateStatus(fmt.Sprintf(app.msg("disk_search_status_searching"), checked))
				}
			})

			if err != nil {
				updateStatus(fmt.Sprintf(app.msg("disk_search_status_error"), err.Error()))
				return
			}

			if cancelCtx.Err() != nil {
				updateStatus(app.msg("disk_search_status_cancelled"))
				return
			}

			if len(found) == 0 {
				updateStatus(app.msg("disk_search_status_not_found"))
				return
			}

			if len(found) == 1 {
				updateStatus(fmt.Sprintf(app.msg("disk_search_status_found"), found[0]))
				fyne.Do(func() {
					popUp.Hide()
					// Обязательно даём пользователю подтвердить. Иначе на Linux
					// с примонтированным Windows-разделом программа молча
					// подхватит чужую копию игры, и сменить её будет негде.
					app.showChoiceDialog(
						app.mainWindow,
						app.msg("path_found_title"),
						fmt.Sprintf(app.msg("path_found_message"), found[0]),
						func(choice int) {
							if choice == 0 {
								resultChan <- GameSearchResult{Path: found[0], Success: true}
							} else {
								resultChan <- GameSearchResult{Success: false}
							}
						},
						app.msg("btn_yes"),
						app.msg("btn_choose_other"),
					)
				})
				return
			}

			// Несколько кандидатов - показываем список выбора
			fyne.Do(func() {
				items := found
				list := widget.NewList(
					func() int { return len(items) },
					func() fyne.CanvasObject { return widget.NewLabel("") },
					func(id widget.ListItemID, obj fyne.CanvasObject) {
						obj.(*widget.Label).SetText(items[id])
					},
				)
				list.OnSelected = func(id widget.ListItemID) {
					popUp.Hide()
					resultChan <- GameSearchResult{Path: items[id], Success: true}
				}

				var newPopUp *widget.PopUp
				newPopUp = widget.NewModalPopUp(
					container.NewVBox(
						widget.NewLabelWithStyle(app.msg("disk_search_multiple_found_title"), fyne.TextAlignCenter, fyne.TextStyle{Bold: true}),
						container.NewVScroll(list),
						widget.NewButton(app.msg("btn_cancel"), func() {
							newPopUp.Hide()
							popUp.Hide()
							resultChan <- GameSearchResult{Success: false}
						}),
					),
					app.mainWindow.Canvas(),
				)
				newPopUp.Resize(fyne.NewSize(DialogMinWidth, DialogMinHeight))
				newPopUp.Show()
				popUp.Hide()
			})
		}()
	}

	manualBtn.OnTapped = func() {
		popUp.Hide()
		fyne.Do(func() {
			dlg := dialog.NewFolderOpen(func(uri fyne.ListableURI, err error) {
				if err == nil && uri != nil {
					path := filepath.FromSlash(uri.Path())
					resultChan <- GameSearchResult{Path: path, Success: true}
				} else {
					resultChan <- GameSearchResult{Success: false}
				}
			}, app.mainWindow)
			dlg.Resize(fyne.NewSize(FileDialogWidth, FileDialogHeight))
			dlg.Show()
		})
	}

	cancelBtn.OnTapped = func() {
		mu.Lock()
		if cancelFunc != nil {
			cancelFunc()
		}
		mu.Unlock()
		popUp.Hide()
		resultChan <- GameSearchResult{Success: false}
	}

	return resultChan
}

// searchGameOnDrives выполняет поиск Darktide в указанных корневых путях
func (app *App) searchGameOnDrives(roots []string, ctx context.Context, progress func(current, total int, currentPath string)) ([]string, error) {
	var results []string
	seen := make(map[string]bool)
	var mu sync.Mutex
	var totalChecked int

	// Папки, которые игнорируем для ускорения. Ключи — в нижнем регистре,
	// проверка идёт через strings.ToLower(name). Windows нечувствителен
	// к регистру имён каталогов ("Program Files" / "PROGRAM FILES" /
	// "Program files" — одна и та же папка), а map[string]bool — чувствителен.
	//
	// ВАЖНО: "Program Files" и "Program Files (x86)" здесь НАМЕРЕННО
	// отсутствуют — именно туда Steam ставит игры по умолчанию
	// (C:\Program Files (x86)\Steam\steamapps\common\...). То же самое
	// касается "Users" (репаки на Рабочем столе/в Загрузках).
	ignoreDirs := map[string]bool{
		// Windows-специфичные
		"windows":                   true,
		"system32":                  true,
		"system":                    true,
		"appdata":                   true,
		"$recycle.bin":              true,
		"system volume information": true,
		"boot":                      true,
		"programdata":               true,
		"microsoft":                 true,
		"windowsapps":               true,
		"wpsystem":                  true,
		"node_modules":              true,
		// Linux / Unix-специфичные
		"proc": true,
		"sys":  true,
		"dev":  true,
		"run":  true,
		"tmp":  true,
		"var":  true,
		"etc":  true,
		"usr":  true,
	}

	// На Unix стандартные установки Steam находятся в скрытых каталогах:
	//   ~/.local/share/Steam/steamapps/common/...      (нативный Steam)
	//   ~/.steam/...                                    (симлинк)
	//   ~/.var/app/com.valvesoftware.Steam/...          (Flatpak)
	// Обычно каталоги с точкой пропускаются, но эти нужно обходить,
	// иначе поиск на Linux вообще никогда не находит Steam-версию.
	allowedHiddenDirs := map[string]bool{
		".steam": true,
		".local": true,
		".var":   true,
	}

	// /mnt/games/SteamLibrary/steamapps/common/Warhammer 40,000 DARKTIDE - 6 уровней.
	// C:\Program Files (x86)\Steam\steamapps\common\Warhammer 40,000 DARKTIDE - 4 уровня.
	// C:\XboxGames\Warhammer 40,000- Darktide\Content\ - 1 уровень (папка игры содержит Content).
	const maxDepth = 8

	var walkDir func(path string, depth int) error
	walkDir = func(path string, depth int) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if depth > maxDepth {
			return nil
		}

		entries, err := os.ReadDir(path)
		if err != nil {
			return nil
		}

		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, "$") {
				continue
			}
			if strings.HasPrefix(name, ".") && !allowedHiddenDirs[strings.ToLower(name)] {
				continue
			}
			if ignoreDirs[strings.ToLower(name)] {
				continue
			}

			fullPath := filepath.Join(path, name)

			// Проверяем, не является ли папка корнем Darktide.
			// Сравнение через нормализацию — ловит и "Warhammer 40,000 DARKTIDE",
			// и Xbox-вариант "Warhammer 40,000- Darktide", и просто "Darktide".
			if isGameDirName(name) && gameDirLooksValid(fullPath) {
				clean := filepath.Clean(fullPath)
				mu.Lock()
				if !seen[clean] {
					seen[clean] = true
					results = append(results, clean)
				}
				mu.Unlock()
				continue
			}

			if depth+1 <= maxDepth {
				totalChecked++
				if progress != nil {
					progress(totalChecked, 0, fullPath)
				}
				walkDir(fullPath, depth+1)
			}
		}
		return nil
	}

	for _, root := range roots {
		select {
		case <-ctx.Done():
			return results, ctx.Err()
		default:
		}
		walkDir(root, 0)
	}

	return results, nil
}
