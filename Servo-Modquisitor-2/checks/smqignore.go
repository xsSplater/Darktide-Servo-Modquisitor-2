// Servo-Modquisitor-2/checks/smqignore.go
package checks

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// IgnoreMarkerFile — файл-маркер внутри папки мода. Наличие этого файла
// (содержимое не важно) означает: программа игнорирует папку.
//
// Контракт:
//   - папка не считается модом (не в allMods / таблице / редакторе правил);
//   - не копируется в профили и не удаляется при смене профиля;
//   - никогда не попадает в mod_load_order.txt;
//   - игра всё ещё может загрузить папку, если её имя есть в load order
//     и внутри валидный .mod — это ограничение самой игры, а не SMQ.
//
// Используется разработчиками модов, чтобы держать в mods/ рабочие
// папки с ассетами рядом с игрой.
const IgnoreMarkerFile = ".smqignore"

// IsIgnoredFolder сообщает, помечена ли папка мода маркером .smqignore.
// Возвращает false, если папка не существует или маркер отсутствует.
func IsIgnoredFolder(name string) bool {
	if name == "" {
		return false
	}
	dir := getModsDir()
	if dir == "" {
		return false
	}
	marker := filepath.Join(dir, name, IgnoreMarkerFile)
	info, err := os.Stat(marker)
	if err != nil {
		return false
	}
	return !info.IsDir()
}

// ListIgnoredFolders возвращает имена папок верхнего уровня modsDir,
// содержащих .smqignore. Порядок — как в os.ReadDir (по имени).
func ListIgnoredFolders() []string {
	dir := getModsDir()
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
			// симлинк на папку — тоже проверяем
			if e.Type()&os.ModeSymlink == 0 {
				continue
			}
			info, err := os.Stat(filepath.Join(dir, e.Name()))
			if err != nil || !info.IsDir() {
				continue
			}
		}
		if fileExists(filepath.Join(dir, e.Name(), IgnoreMarkerFile)) {
			out = append(out, e.Name())
		}
	}
	return out
}

// GetIgnoredModsInfo возвращает ModInfo-записи для всех игнорируемых
// папок — для отображения в Dev Mode (серые строки с пометкой Ignored).
//
// В обычном режиме (Dev Mode OFF) это не используется: ignored-папки
// скрыты полностью, включая из allMods.
//
// Записи имеют IsIgnored=true. Активность — всегда false (игра их не
// грузит через load order). Broken/Missing/Incompatible/Obsolete не
// вычисляются — они не имеют смысла для игнорируемой папки.
func GetIgnoredModsInfo(lang string, forceEnglish bool) []ModInfo {
	modDBMutex.RLock()
	defer modDBMutex.RUnlock()

	modsPath := getModsDir()
	folders := ListIgnoredFolders()
	if len(folders) == 0 {
		return nil
	}

	noteText := "Ignored"
	if msgGetter != nil {
		if v := msgGetter("note_ignored"); v != "" {
			noteText = v
		}
	}

	var mods []ModInfo
	for _, name := range folders {
		fullPath := filepath.Join(modsPath, name)
		mod := ModInfo{
			Name:      name,
			IsIgnored: true,
			Active:    false,
			Note:      noteText,
		}

		if fi, err := os.Stat(fullPath); err == nil {
			mod.ModTime = fi.ModTime()
		}

		// Метаданные из mod_database.json — если запись есть,
		// показываем нормальное имя/автора/описание; если нет —
		// остаётся имя папки.
		if db, ok := modDBMap[strings.ToLower(name)]; ok && db.Folder != "" {
			mod.Author = db.Author
			mod.Category = db.Category
			mod.URL = db.URL
			mod.SourceCodeURL = db.SourceCodeURL
			mod.NexusPictureURL = db.NexusPictureURL
			mod.Description = PickLocalized(db.Description, lang)
			mod.Note = JoinNotes(mod.Note, PickLocalized(db.Note, lang))
			if forceEnglish {
				if en := PickLocalized(db.Name, "en"); en != "" {
					mod.DisplayName = en
				}
			} else {
				if dn := PickLocalized(db.Name, lang); dn != "" {
					mod.DisplayName = dn
				}
			}
		}
		if mod.DisplayName == "" {
			mod.DisplayName = name
		}

		mods = append(mods, mod)
	}
	return mods
}

// LogIgnoredSkip — хелпер для логов из сканеров: пишет строку о том,
// что папка пропущена из-за .smqignore. Не вызывается автоматически
// (иначе лог будет забит), используется точечно в местах, где пропуск
// неочевиден пользователю.
func LogIgnoredSkip(folder, where string) {
	appendLogToFileSafe(fmt.Sprintf(
		"ignored folder %q skipped in %s (.smqignore)", folder, where))
}
