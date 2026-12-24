// Servo-Modquisitor-2/app.go
package main

import (
	"Servo-Modquisitor/checks"
	"Servo-Modquisitor/sorter"
	"Servo-Modquisitor/themes"
	"encoding/json"
	"fmt"
	"image/color"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

type Config struct {
	CustomColors    map[string]color.NRGBA `json:"custom_colors"`
	CustomBaseTheme string                 `json:"custom_base_theme"` // "dark" | "light" | "highcontrast"

	InitialSetupDone          bool    `json:"initial_setup_done"`
	ForceEnglishModNames      bool    `json:"force_english_mod_names"`
	ModsGloballyEnabled       bool    `json:"mods_globally_enabled"`
	ShowSystemMods            bool    `json:"show_system_mods"`
	ShowModListAfterSort      bool    `json:"show_mod_list_after_sort"`
	SkipSortFilesPrompt       bool    `json:"skip_sort_files_prompt"`
	SuppressAMLWarning        bool    `json:"suppress_aml_warning"`
	WindowMaximized           bool    `json:"window_maximized"`
	FirstRunWizardDisabled    bool    `json:"first_run_wizard_disabled"`
	WizardHelpInstalled       bool    `json:"wizard_help_installed"`
	StatusRowSpacing          float32 `json:"status_row_spacing"`
	StatusFontSize            float32 `json:"status_font_size"`
	WindowHeight              int     `json:"window_height"`
	WindowWidth               int     `json:"window_width"`
	LogFileSizeLimit          int64   `json:"log_file_size_limit"`
	DateFormat                string  `json:"date_format"`
	GameRoot                  string  `json:"game_root"`
	Language                  string  `json:"language"`
	LastMandatoryRulesVersion string  `json:"last_mandatory_rules_version"`
	LastModDatabaseVersion    string  `json:"last_mod_database_version"`
	LastUpdateCheck           string  `json:"last_update_check"`
	ModsPath                  string  `json:"mods_path"`
	Theme                     string  `json:"theme"`
	UpdateCheckFrequency      string  `json:"update_check_frequency"`
	ActiveProfile             string  `json:"active_profile"`
	// Указатели, а не bool: nil = «не задано», используется дефолт.
	// Так старые config.json (без этих ключей) не ломают поведение:
	// окно продолжит подниматься на передний план, а подтверждение
	// скачивания останется включённым.
	AutoFocusWindow     *bool `json:"auto_focus_window,omitempty"`
	AutoConfirmDownload *bool `json:"auto_confirm_download,omitempty"`

	// Синхронизация профилей
	LastProfileSync       string `json:"last_profile_sync,omitempty"`
	ProfileSyncAutoChoice string `json:"profile_sync_auto_choice,omitempty"` // "" | "save" | "load"
	BackupsLimit          int    `json:"backups_limit,omitempty"`

	// AutoSortBeforeLaunch — при запуске игры из UI сначала выполняются
	// проверки и сортировка (как по кнопке «Автосортировка»), затем
	// запускается игра. Диалоги показываются: пользователь может
	// отменить шаг (например, открыть страницу required-мода —
	// тогда игра не запустится).
	//
	// На ярлык «Quick Launch» (--play) не влияет: там тихий режим
	// без проверок.
	AutoSortBeforeLaunch bool `json:"auto_sort_before_launch,omitempty"`

	// DevMode включает режим разработчика модов. В нём:
	//   - папки с .smqignore видны в таблице (серые, с пометкой Ignored);
	//   - в контекстном меню ПКМ появляется Ignore folder / Stop ignoring.
	//
	// Сам механизм игнора (.smqignore) работает всегда — DevMode
	// управляет только видимостью в UI и тумблером.
	DevMode bool `json:"dev_mode,omitempty"`

	// SuppressOAuthPrompt — не показывать окно «требуется вход в Nexus»
	// при старте и при 401. Пользователь явно отказался от OAuth.
	// Программа продолжает работать в ручном режиме.
	SuppressOAuthPrompt bool `json:"suppress_oauth_prompt"`

	// Пропущенные версии
	SkippedProgramVersion string `json:"skipped_program_version,omitempty"`
	SkippedSortingVersion string `json:"skipped_sorting_version,omitempty"`
}

type ModVersionInfo struct {
	Timestamp   int64  `json:"timestamp"`
	Version     string `json:"version"`
	Folder      string `json:"folder"`
	Source      string `json:"source,omitempty"`
	InstalledAt int64  `json:"installed_at,omitempty"`

	// Данные установленного файла/варианта (per-profile).
	// Нужны для модов, у которых несколько файлов на Nexus
	// распаковываются в одну и ту же папку (Main / Optional /
	// Miscellaneous варианты с одинаковым folder).
	//
	// FilePattern — стабильный нормализованный паттерн ветки,
	//   например "enemiesimproved809" или
	//   "enemiesimprovedno3deditor809". Используется при проверке
	//   обновлений, чтобы не перескочить на другой вариант.
	// FileName — исходное имя скачанного архива (для отладки/лога).
	// VariantName — суффикс варианта для UI, например "(No 3D Editor)".
	FilePattern string `json:"file_pattern,omitempty"`
	FileName    string `json:"file_name,omitempty"`
	VariantName string `json:"variant_name,omitempty"`
}

// App — корневой объект приложения.
//
// ПОРЯДОК ВЗЯТИЯ МЬЮТЕКСОВ (если нужно несколько одновременно):
//
//	loadOrderMutex → cfgMutex
//	loadOrderMutex → modsMutex   (кратковременно, через buildLoadOrderEntries)
//	cfgMutex → modsMutex         (например, в loadDataAfterInit)
//
// loadOrderMutex — внешний по отношению к cfgMutex и modsMutex.
// Внутри loadOrderMutex нельзя: appendLog (делает fyne.Do), showChoiceDialog*,
// refreshModList, любой другой вызов Fyne API. Для лога из-под
// loadOrderMutex используйте только appendLogToFile.
//
// gameRootMutex, logFileMu — независимы (берутся по одному).
// Мьютексы кэшей (VersionCache.mu, ChangelogCache.mu, OAuthState.mu,
// NXMListener.mu) — локальные для своих сервисов, с чужими мьютексами
// не пересекаются.
//
// Обратный порядок запрещён. Мьютексы кэшей (VersionCache.mu,
// ChangelogCache.mu, OAuthState.mu, NXMListener.mu) — локальные для
// своих сервисов, с чужими мьютексами не пересекаются.
//
// Инварианты по данным:
//
//   - versionCache соответствует cfg.ActiveProfile. Читать/писать
//     их парой можно только под cfgMutex + внутри VersionCache.
//   - Списки модов (allMods, displayedMods, systemMods, modDatabase)
//     вынесены в ModsState (см. mods_state.go); доступны через embed
//     как app.allMods и т.д. Порядок блокировок — см. ModsState.
//   - Изменяемое UI-состояние (selectedMod*, orderDirty, amlDetected
//     и т.д.) вынесено в UIState (см. ui_state.go); доступны через
//     embed как app.selectedModName и т.д.
//   - UI-виджеты (modTable, mainWindow, ...) остаются в App и трогаем
//     их только из главного потока Fyne (через fyne.Do из горутин).
type App struct {
	// ─── Встроенные сервисы состояния ──────────────────────────────
	// ModsState группирует allMods/displayedMods/systemMods/modDatabase
	// с их мьютексом. UIState — изменяемое UI-состояние. Оба встроены,
	// поэтому поля доступны напрямую как app.allMods, app.orderDirty
	// и т.д.
	ModsState
	UIState

	// ─── Ядро и настройки ──────────────────────────────────────────
	cfg   *Config
	myApp fyne.App
	// messages хранит текущую карту переводов. Атомарный указатель,
	// потому что loadLanguage подменяет её целиком, а читается она
	// из UI-потока и из фоновых горутин (обновления, установка,
	// логирование). Старый map не мутируется — только заменяется.
	messages atomic.Pointer[map[string]string]

	// ─── Окна и верхнеуровневые контейнеры ─────────────────────────
	mainWindow     fyne.Window
	launchGameFunc func(version GameVersion, gameRoot string, skipLauncher bool) error
	gameRoot       string
	patcherType    PatcherType

	// ─── Кэши версий / метаданных (защищены cacheMutex / latestMutex) ─
	versionCache *VersionCache
	changelog    *ChangelogCache

	// versionCacheSaveTimer + versionCacheSaveMu реализуют debounce
	// записи nexus_versions.json. При установке пачки модов
	// saveNexusVersionCache вызывается десятки раз подряд; без
	// debounce каждый вызов делает полную перезапись файла
	// (сотни КБ JSON), и это окно — самая частая точка отказа.
	//
	// Логика: таймер взводится на 2 сек. Каждый новый вызов
	// saveNexusVersionCache останавливает старый таймер и взводит
	// новый. Через 2 секунды тишины — одна реальная запись.
	// При выходе приложения flushNexusVersionCache() пишет
	// немедленно, не дожидаясь таймера.
	versionCacheSaveTimer *time.Timer
	versionCacheSaveMu    sync.Mutex

	userNotes *userNotesStore

	// ─── UI-виджеты ────────────────────────────────────────────────
	// Всё ниже — только для главного потока Fyne.
	modTable             *widget.Table
	headerTable          *widget.Table
	tableBorderContainer *fyne.Container
	tableBorder          *widget.ThemedRectangle // оранжевая, «грязное» состояние
	// amlTableBorder — постоянная жёлтая рамка вокруг таблицы, пока
	// обнаружен AML. Живёт параллельно с tableBorder: при AML+dirty
	// обе показываются одновременно, dirty сверху (важнее «сохрани»),
	// AML чуть толще — торчит тонкой жёлтой полоской снаружи.
	amlTableBorder     *widget.ThemedRectangle
	managePanel        *fyne.Container
	descCardContent    *fyne.Container
	descCardScroll     *container.Scroll
	consoleScroll      *container.Scroll
	descExtraContainer *fyne.Container

	screenBgRect    *widget.ThemedRectangle
	headerBoxBgRect *widget.ThemedRectangle
	// tipBgRect         *canvas.Rectangle
	topPanelBgRect    *widget.ThemedRectangle
	managePanelBgRect *widget.ThemedRectangle
	descCardBgRect    *widget.ThemedRectangle
	descTitle         *canvas.Text
	logHeaderText     *canvas.Text

	manageBtn           *CustomButton
	selectAllBtn        *CustomButton
	deselectAllBtn      *CustomButton
	enableSelectedBtn   *CustomButton
	disableSelectedBtn  *CustomButton
	enableAllBtn        *CustomButton
	disableAllBtn       *CustomButton
	btnRemoveAll        *CustomButton
	btnRemoveSelected   *CustomButton
	moveToTopBtn        *CustomButton
	moveToBottomBtn     *CustomButton
	openFolderBtn       *CustomButton
	btnToggle           *CustomButton
	btnSaveOrder        *CustomButton
	btnRefresh          *CustomButton
	btnBrowser          *CustomButton
	btnInstall          *CustomButton
	btnRemove           *CustomButton
	btnUp               *CustomButton
	btnDown             *CustomButton
	btnLaunchNormal     *CustomButton
	btnLaunchNoLauncher *CustomButton
	btnSortChecks       *CustomButton
	btnUpdateMod        *CustomButton
	btnUpdateSelected   *CustomButton
	btnCheckUpdates     *CustomButton
	btnEditVersion      *CustomButton
	searchClearBtn      *CustomButton
	btnAMLConfig        *CustomButton
	profileSyncBtn      *CustomButton
	btnEditNote         *CustomButton

	selectColumnBgRes fyne.Resource
	toggleOffIcon     fyne.Resource
	toggleOnIcon      fyne.Resource

	// statusLabel   *widget.Label
	moveLabel     *widget.Label
	descAuthor    *widget.Label
	descInstalled *widget.Label
	descBody      *widget.Label
	filterLabel   *widget.Label
	counterLabel  *widget.Label

	descUserNote *widget.Label
	profileLabel *widget.Label

	descMetaSection     *fyne.Container
	descUserNoteSection *fyne.Container
	descTitleSep        *fyne.Container
	descBodySep         *fyne.Container

	// Секция «Статус» — вертикальный список: иконка + расшифровка
	// для тех состояний, что не показываются в таблице (или показаны
	// в виде иконки без текста). Вкл/Выкл и Mandatory сюда НЕ попадают:
	// они не требуют расшифровки в карточке.
	descStatusTitle   *widget.Label
	descStatusList    *fyne.Container
	descStatusSection *fyne.Container

	// Секция «Проблемы» — что мешает моду работать или конфликтует
	// с другими модами. Три возможных источника: MissingFolder,
	// Broken, Incompatible. Скрыта, если ничего нет.
	descProblemsTitle   *widget.Label
	descProblemsList    *fyne.Container
	descProblemsSection *fyne.Container

	// descVersionGrid — правая колонка метаданных, блок «версия + даты»
	// в виде таблицы: подписи слева, значения справа. layout.FormLayout
	// сам выравнивает колонку подписей по ширине самой длинной из них,
	// поэтому значения начинаются в одной вертикали.
	descVersionGrid       *fyne.Container
	descVersionLblVersion *widget.Label
	descVersionValVersion *widget.Label
	// Строка «Вариант» в блоке версий правой карточки.
	// Показывает ModVersionInfo.VariantName (например, "(No 3D Editor)")
	// для модов, у которых на Nexus несколько файлов распаковываются
	// в одну папку. Для Main-варианта строка скрыта целиком —
	// отсутствие строки = «это основной файл».
	descVariantLbl *widget.Label
	descVariantVal *widget.Label
	descVariantRow *fyne.Container

	descVersionLblLatest *widget.Label
	descVersionValLatest *widget.Label
	descVersionLblOrig   *widget.Label
	descVersionValOrig   *widget.Label
	descVersionLblUpd    *widget.Label
	descVersionValUpd    *widget.Label
	descCategoryVal      *widget.Label
	descCategoryLbl      *widget.Label

	// ─── Thumbnail в правой карточке описания ─────────────────────
	// descThumbnailBox — фиксированного размера контейнер с фоном-
	// заглушкой; внутри — descThumbnail. Пока идёт загрузка или у
	// мода нет картинки, видна только заглушка (или весь box скрыт).
	descThumbnail    *canvas.Image
	descThumbnailBox *fyne.Container
	descThumbnailBg  *widget.ThemedRectangle
	// descThumbnailBorder — тонкая рамка-обводка поверх картинки.
	// Отдельный слой нужен потому, что фон (descThumbnailBg) лежит
	// ПОД картинкой и при FillMode=Stretch обводка на нём была бы
	// перекрыта содержимым. Рамка сверху видна всегда.
	descThumbnailBorder *widget.ThemedRectangle
	// descThumbnailURL — URL, для которого сейчас ожидается/показана
	// картинка. Нужен, чтобы отбрасывать ответы «прошлых» модов, если
	// пользователь быстро переключается между строками таблицы.
	descThumbnailURL string
	// thumbnailCache — кэш в памяти по URL. Живёт до закрытия программы.
	// При 294 модах и ~30 КБ на картинку это ~1-2 МБ, не проблема.
	thumbnailCache   map[string]fyne.Resource
	thumbnailCacheMu sync.Mutex

	// Placeholder для пустого состояния: пульсирующее лого + крупный
	// заголовок + серая подсказка. Показывается вместо содержимого
	// карточки мода, когда ни один мод не выбран.
	//
	// Лого состоит из двух слоёв (glow и сам логотип), которые
	// анимируются в противофазе — эффект «дыхания» как в CSS
	// gentlePulse на OAuth-странице.
	descPlaceholder      *fyne.Container
	descPlaceholderLogo  *canvas.Image
	descPlaceholderGlow  *canvas.Image
	descPlaceholderTitle *canvas.Text
	descPlaceholderHint  *canvas.Text

	// descModContent — вся карточка конкретного мода (header с кнопками,
	// метаданные, ссылки, версии, описание, changelog). Скрывается целиком
	// в пустом состоянии. Благодаря этому все сепараторы и кнопки исчезают
	// автоматически — не нужно точечно гасить каждый из них.
	descModContent *fyne.Container

	// descCardOverlay — полупрозрачный чёрный прямоугольник поверх
	// фона карточки. Показывается вместе с placeholder'ом, пока мод
	// не выбран: придаёт лёгкое «выключенное» состояние пустой
	// карточке и визуально отделяет её от заполненной. Скрыт, когда
	// мод выбран.
	descCardOverlay *widget.ThemedRectangle

	moveToEntry    *widget.Entry
	searchEntry    *widget.Entry
	descURL        *widget.Hyperlink
	sourceCodeLink *widget.Hyperlink
	logWindow      *widget.RichText
	filterPicker   *FilterPicker
	profileSelect  *widget.Select

	// ─── OAuth ─────────────────────────────────────────────────────
	oauth *OAuthState
	// loggedIn — кэш состояния авторизации. Реальное обращение к
	// системному keyring (keyring.Get) дорогое, а isLoggedIn()
	// вызывается из buildMainMenu, то есть на каждое обновление меню
	// в UI-потоке. Кэш обновляется только при старте, логине, логауте
	// и провале refresh-токена.
	loggedIn atomic.Bool
	// amlWarnedLastState — хранит предыдущее значение amlDetected,
	// для которого мы уже вывели предупреждение в консоль.
	// refreshModList вызывается много раз за сессию (при любой
	// операции с модами), и без этого флага appendLog заспамил
	// бы консоль десятками одинаковых сообщений. Логируем только
	// при смене состояния: false → true и true → false.
	amlWarnedLastState atomic.Bool
	// authExpiredHandled — защита от спама диалогом «сессия истекла».
	// Параллельные запросы к Nexus могут вернуть 401 одновременно;
	// без этого флага каждый открывал бы своё окно. Устанавливается
	// в true при первой обработке, сбрасывается через 10 секунд
	// (чтобы пользователь мог снова увидеть окно, если не залогинился)
	// или при успешном логине (saveOAuthTokens).
	authExpiredHandled atomic.Bool
	// batchActive == true, пока runBatchRunner обрабатывает батч.
	// В этом режиме finalizeModInstallUI НЕ трогает UI на каждый мод:
	// runBatchRunner в конце сам делает один refreshModList + sync + save.
	batchActive atomic.Bool

	// ─── Лог ───────────────────────────────────────────────────────
	logFile   *os.File
	logFileMu sync.Mutex // сериализует запись в logFile из разных горутин

	// ─── Сеть ──────────────────────────────────────────────────────
	nxm *NXMListener
	// batchInstallChan используется для сигнала от процесса установки
	// (NXM или внутренний), что мод установлен и готов к следующему шагу.
	batchInstallChan chan BatchSignal

	// pendingNXMURL — URL, пришедший при старте, когда программа
	// ещё не была запущена. Обрабатывается после старта NXMListener,
	// когда уже есть gameRoot/ModsPath и загружены переводы.
	pendingNXMURL string

	// ─── Тема ──────────────────────────────────────────────────────
	// lastAppliedTheme хранит тему, для которой refreshThemeColors уже
	// отработал. Fyne зовёт listeners из settings.apply() не только при
	// SetTheme, но и при перезагрузке settings.json (fileChanged), смене
	// Scale/PrimaryColor и смене системного варианта темы (Linux/Windows).
	// Без фильтра UI перерисовывался бы на каждое такое событие.
	//
	// Читается и пишется только в UI-потоке: SetTheme вызывается из
	// UI-событий (меню, редактор тем), fileChanged и applyVariant — через
	// fyne.Do. Отдельный мьютекс не нужен.
	lastAppliedTheme fyne.Theme

	// ─── Мьютексы (порядок взятия — см. комментарий над App) ──────
	cfgMutex      sync.RWMutex // защищает cfg
	gameRootMutex sync.RWMutex // защищает gameRoot и patcherType
	// loadOrderMutex сериализует запись mod_load_order.txt и его
	// синхронизацию с игровой папкой. Участники: saveCurrentOrder,
	// runAllChecks (через sorter), syncLoadOrderToGame. Порядок:
	// берётся последним, ничего внутри не вкладывается.
	loadOrderMutex sync.Mutex
	// openWindowsMu защищает openWindows. Порядок: независимый,
	// с другими мьютексами App не пересекается — берётся только
	// на короткий lock/unlock в acquireWindow/registerWindow.
	openWindowsMu sync.Mutex
	openWindows   map[string]fyne.Window
	// Остальные мьютексы живут внутри сервисов:
	//   versionCache → app.versionCache (version_cache.go)
	//   changelog*   → app.changelog    (changelog_cache.go)
	//   oauth*       → app.oauth        (oauth_state.go)
	//   nxm*         → app.nxm          (nxm_listener.go)
	//   modsMutex    → app.modsMutex    (встроен через ModsState)
}

const CleanProfileMarker = ".clean_profile"

// msg возвращает перевод по ключу. Безопасно вызывать из любой
// горутины.
func (app *App) msg(key string) string {
	m := app.messages.Load()
	if m == nil {
		return ""
	}
	return (*m)[key]
}

// setMessages атомарно подменяет карту переводов.
func (app *App) setMessages(newMap map[string]string) {
	app.messages.Store(&newMap)
}

func NewApp(cfg *Config, myApp fyne.App) *App {
	app := &App{
		cfg:   cfg,
		myApp: myApp,
	}
	app.setMessages(map[string]string{})
	app.versionCache = NewVersionCache(func(msg string) { app.appendLogToFile(msg) })
	app.changelog = NewChangelogCache()
	app.nxm = NewNXMListener(app.handleNXMLink)
	app.oauth = NewOAuthState()

	app.cleanupLegacyTokenFile()

	app.batchInstallChan = make(chan BatchSignal, 4) // 4 — чтобы случайные stale-сигналы не блокировали

	app.openWindows = make(map[string]fyne.Window)

	app.selectedModIndex.Store(-1)
	// Однократное обращение к keyring на старте — до того, как
	// buildMainMenu начнёт активно дёргать isLoggedIn().
	app.refreshLoginState()
	app.loadLanguage(cfg.Language)

	switch cfg.Theme {
	case "light":
		myApp.Settings().SetTheme(&themes.ForcedLightTheme{})
	case "highcontrast":
		myApp.Settings().SetTheme(&themes.HighContrastTheme{})
	case "custom":
		colors := make(map[string]color.Color, len(cfg.CustomColors))
		for k, v := range cfg.CustomColors {
			colors[k] = v
		}
		base := pickBaseTheme(cfg.CustomBaseTheme)
		myApp.Settings().SetTheme(&themes.CustomTheme{Colors: colors, Base: base})
	default:
		myApp.Settings().SetTheme(&themes.ForcedDarkTheme{})
	}

	// Запоминаем тему на момент старта — чтобы первый callback listener'а
	// не считался «сменой темы» (иначе refreshThemeColors дёрнется зря,
	// когда UI ещё не построен).
	app.lastAppliedTheme = myApp.Settings().Theme()

	// Подписка на смену темы. Listener вызывается из settings.apply() в
	// UI-потоке: SetTheme — синхронно из UI-события; fileChanged и
	// applyVariant — через fyne.Do. Фильтр по lastAppliedTheme отсекает
	// ложные срабатывания при перезагрузке settings.json и смене Scale.
	myApp.Settings().AddListener(func(s fyne.Settings) {
		if s.Theme() == app.lastAppliedTheme {
			return
		}
		app.lastAppliedTheme = s.Theme()
		app.refreshThemeColors()
	})

	root := cfg.GameRoot
	if root == "" {
		root = getGameRootLegacy()
	}
	app.setGameState(root, detectPatcherTypeWithRoot(root))

	app.userNotes = newUserNotesStore()
	app.thumbnailCache = make(map[string]fyne.Resource)

	return app
}

func getGameRootLegacy() string {
	exePath, _ := os.Executable()
	dir := filepath.Dir(exePath)
	for {
		if detectGameVersion(dir) != VersionUnknown {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// loadNexusVersionCache читает кэш версий для активного профиля.
// Тонкая обёртка над versionCache.LoadFromProfile — оставлена для
// совместимости call-sites.
func (app *App) loadNexusVersionCache() {
	app.cfgMutex.RLock()
	activeProfile := app.cfg.ActiveProfile
	app.cfgMutex.RUnlock()

	if activeProfile == "" {
		app.versionCache.ReplaceAll(nil)
		return
	}

	app.versionCache.LoadFromProfile(app.profilePath(activeProfile))

	if app.versionCache.Len() > 0 {
		app.saveNexusVersionCache()
	}
}

// saveNexusVersionCache откладывает запись кэша на 2 секунды.
// Многократные вызовы подряд (установка пачки модов, batch update)
// схлопываются в одну реальную запись. См. flushNexusVersionCache
// для немедленной записи.
func (app *App) saveNexusVersionCache() {
	app.versionCacheSaveMu.Lock()
	defer app.versionCacheSaveMu.Unlock()
	if app.versionCacheSaveTimer != nil {
		app.versionCacheSaveTimer.Stop()
	}
	app.versionCacheSaveTimer = time.AfterFunc(2*time.Second, func() {
		app.flushNexusVersionCache()
	})
}

// flushNexusVersionCache немедленно пишет кэш на диск. Останавливает
// отложенный таймер (если он был) и вызывает реальное сохранение.
// Безопасна для параллельного вызова — мутекс сериализует.
func (app *App) flushNexusVersionCache() {
	app.versionCacheSaveMu.Lock()
	if app.versionCacheSaveTimer != nil {
		app.versionCacheSaveTimer.Stop()
		app.versionCacheSaveTimer = nil
	}
	app.versionCacheSaveMu.Unlock()

	app.cfgMutex.RLock()
	activeProfile := app.cfg.ActiveProfile
	app.cfgMutex.RUnlock()
	if activeProfile == "" {
		return
	}

	if err := app.versionCache.SaveToProfile(app.profilePath(activeProfile)); err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to write nexus versions cache: %v", err))
	}
}

func configFilePath() string {
	dir, _ := os.UserConfigDir()
	appDir := filepath.Join(dir, ConfigFolderSMQ)
	if err := os.MkdirAll(appDir, 0755); err != nil {
		log.Printf("Failed to create config directory: %v", err)
	}
	return filepath.Join(appDir, FileNameConfig)
}

func loadConfig() *Config {
	path := configFilePath()
	data, err := os.ReadFile(path)
	if err != nil {
		log.Printf("Config file not found, using defaults: %v", err)
		return defaultConfig()
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		log.Printf("Failed to parse config, using defaults: %v", err)
		return defaultConfig()
	}
	if c.UpdateCheckFrequency == "" {
		c.UpdateCheckFrequency = "every_start"
	}
	if !c.InitialSetupDone {
		c.ShowSystemMods = true
	}
	c.ModsPath = filepath.FromSlash(c.ModsPath)
	c.GameRoot = filepath.FromSlash(c.GameRoot)
	return &c
}

func defaultConfig() *Config {
	return &Config{
		Language:               "en",
		Theme:                  "dark",
		DateFormat:             "dd-mm-yyyy",
		UpdateCheckFrequency:   "every_start",
		ShowSystemMods:         true,
		ShowModListAfterSort:   true,
		FirstRunWizardDisabled: false,
		WizardHelpInstalled:    false,
		CustomBaseTheme:        "dark",
	}
}

func saveConfig(c *Config) {
	path := configFilePath()
	data, err := json.MarshalIndent(c, "", "	")
	if err != nil {
		log.Printf("Failed to marshal config: %v", err)
		return
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		log.Printf("Failed to save config: %v", err)
	}
}

// saveConfigSafe сохраняет текущий конфиг с защитой от гонок.
// Делает снимок cfg под cfgMutex.RLock (включая глубокую копию
// CustomColors), затем сохраняет копию. Безопасен для вызова из
// любого места, где cfg может параллельно меняться.
func (app *App) saveConfigSafe() {
	app.cfgMutex.RLock()
	cfgCopy := *app.cfg
	if app.cfg.CustomColors != nil {
		cfgCopy.CustomColors = make(map[string]color.NRGBA, len(app.cfg.CustomColors))
		for k, v := range app.cfg.CustomColors {
			cfgCopy.CustomColors[k] = v
		}
	}
	app.cfgMutex.RUnlock()
	saveConfig(&cfgCopy)
}

func (app *App) syncVersionCache() {
	exePath, err := os.Executable()
	if err == nil {
		if info, err := os.Stat(exePath); err == nil {
			ts := info.ModTime().Unix()
			if saved, ok := app.getCachedVersion(NexusCacheKeyProgram); !ok || saved.Version != AppVersion {
				app.setCachedVersion(NexusCacheKeyProgram, ModVersionInfo{
					Timestamp: ts,
					Version:   AppVersion,
					Folder:    "Program",
					Source:    "nexus",
				})
				app.saveNexusVersionCache()
				app.appendLogToFile(app.msg("log_version_cached_program") + AppVersion)
			}
		}
	}

	app.cfgMutex.RLock()
	dbVersion := app.cfg.LastModDatabaseVersion
	app.cfgMutex.RUnlock()

	if dbVersion != "" {
		dbPath := filepath.Join(checks.GlobalDataDir(), FileNameModDatabase)

		if info, err := os.Stat(dbPath); err == nil {
			ts := info.ModTime().Unix()
			if saved, ok := app.getCachedVersion(NexusCacheKeyRules); !ok || saved.Version != dbVersion {
				app.setCachedVersion(NexusCacheKeyRules, ModVersionInfo{
					Timestamp: ts,
					Version:   dbVersion,
					Folder:    "Sorting Rules",
					Source:    "nexus",
				})
				app.saveNexusVersionCache()
				app.appendLogToFile(app.msg("log_version_cached_sort") + dbVersion)
			}
		}
	}
}

var (
	rawMessages     map[string]map[string]string
	rawMessagesOnce sync.Once
	rawMessagesErr  error
)

func loadRawMessages() (map[string]map[string]string, error) {
	rawMessagesOnce.Do(func() {
		data, err := embeddedFiles.ReadFile(FileNameMessages)
		if err != nil {
			rawMessagesErr = fmt.Errorf("cannot read messages.json: %w", err)
			return
		}
		if err := json.Unmarshal(data, &rawMessages); err != nil {
			rawMessagesErr = fmt.Errorf("cannot unmarshal messages.json: %w", err)
		}
	})
	return rawMessages, rawMessagesErr
}

func (app *App) loadLanguage(lang string) error {
	raw, err := loadRawMessages()
	if err != nil {
		return err
	}
	newMessages := make(map[string]string, len(raw))
	for key, trans := range raw {
		if val, ok := trans[lang]; ok && val != "" {
			newMessages[key] = val
		} else if val, ok := trans["en"]; ok && val != "" {
			newMessages[key] = val
		} else {
			for _, v := range trans {
				if v != "" {
					newMessages[key] = v
					break
				}
			}
		}
	}
	app.setMessages(newMessages)
	return nil
}

func (app *App) getTitle() string {
	return app.msg("app_title_long")
}

func (app *App) formatDate(t time.Time, pattern string) string {
	switch pattern {
	case "yyyy-mm-dd":
		return t.Format(YYYYMMDD_TimeFormat)
	case "mm-dd-yyyy":
		return t.Format(MMDDYYYY_TimeFormat)
	default:
		return t.Format(DDMMYYYY_TimeFormat)
	}
}

type ModDatabaseFile struct {
	Version string              `json:"version"`
	Mods    []checks.ModDBEntry `json:"mod_database"`
}

func (app *App) loadModDatabase(filename string) error {
	fullPath := filepath.Join(checks.GlobalDataDir(), filename)
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", fullPath, err)
	}
	var container ModDatabaseFile
	if err := json.Unmarshal(data, &container); err != nil {
		if syntaxErr, ok := err.(*json.SyntaxError); ok {
			offset := int(syntaxErr.Offset)
			line, col := 1, 1
			for i := 0; i < offset && i < len(data); i++ {
				if data[i] == '\n' {
					line++
					col = 1
				} else {
					col++
				}
			}
			start := offset - 20
			if start < 0 {
				start = 0
			}
			end := offset + 20
			if end > len(data) {
				end = len(data)
			}
			snippet := string(data[start:end])
			return fmt.Errorf("JSON error in %s at line %d, col %d: %v\nnear: ...%s...", fullPath, line, col, syntaxErr, snippet)
		}
		return fmt.Errorf("cannot unmarshal %s: %w", fullPath, err)
	}
	app.modsMutex.Lock()
	app.modDatabase = container.Mods
	app.modsMutex.Unlock()
	app.cfgMutex.Lock()
	app.cfg.LastModDatabaseVersion = container.Version
	app.cfgMutex.Unlock()
	app.saveConfigSafe()
	return nil
}

func convertDeps(deps []checks.FlatDependency) []sorter.ModDependency {
	out := make([]sorter.ModDependency, len(deps))
	for i, d := range deps {
		out[i] = sorter.ModDependency{Dependent: d.Dependent, Required: d.Required}
	}
	return out
}

func (app *App) isModActive(name string) bool {
	mod, ok := app.findModByName(name)
	return ok && mod.Active
}

func (app *App) logVersions() {
	extVer := checks.GetExternalVersion()
	app.cfgMutex.RLock()
	dbVer := app.cfg.LastModDatabaseVersion
	app.cfgMutex.RUnlock()

	app.appendLog(fmt.Sprintf(app.msg("log_version_program"), AppVersion))
	app.appendLog(fmt.Sprintf(app.msg("log_version_sort"), extVer))
	app.appendLogToFile(fmt.Sprintf("mandatory_obsolete_incompatible_dependencies.json version: %s", extVer))
	app.appendLog(fmt.Sprintf(app.msg("log_version_moddb"), dbVer))
	app.appendLogToFile(fmt.Sprintf("mod_database.json version: %s", dbVer))
}

func (app *App) initializePaths() {
	app.cfgMutex.RLock()
	modsPath := app.cfg.ModsPath
	gameRoot := app.cfg.GameRoot
	app.cfgMutex.RUnlock()

	if modsPath != "" {
		if _, err := os.Stat(modsPath); err == nil {
			if gameRoot == "" {
				app.cfgMutex.Lock()
				app.cfg.GameRoot = filepath.Dir(modsPath)
				app.cfgMutex.Unlock()
				app.saveConfigSafe()
			}
			return
		}
		app.cfgMutex.Lock()
		app.cfg.ModsPath = ""
		app.cfg.GameRoot = ""
		app.cfgMutex.Unlock()
		app.saveConfigSafe()
	}

	autoRoot := autoFindGameRoot()
	if autoRoot != "" {
		choiceChan := make(chan int, 1)
		go func() {
			choice := app.showChoiceDialogSync(
				app.mainWindow,
				app.msg("path_found_title"),
				fmt.Sprintf(app.msg("path_found_message"), autoRoot),
				app.msg("btn_yes"),
				app.msg("btn_choose_other"),
			)
			choiceChan <- choice
		}()
		choice := <-choiceChan
		if choice == 0 {
			app.setGamePaths(autoRoot)
			return
		}
	}

	exePath, _ := os.Executable()
	exeDir := filepath.Dir(exePath)
	guessedRoot := findGameRootFrom(exeDir)
	if guessedRoot != "" {
		choice := app.showChoiceDialogSync(
			app.mainWindow,
			app.msg("path_found_title"),
			fmt.Sprintf(app.msg("path_found_message"), guessedRoot),
			app.msg("btn_yes"),
			app.msg("btn_choose_other"),
		)
		if choice == 0 {
			app.setGamePaths(guessedRoot)
			return
		}
	}

	diskSearchResult := app.showDiskSearchDialog()
	res := <-diskSearchResult
	if res.Success && res.Path != "" {
		app.setGamePaths(res.Path)
		return
	}

	done := make(chan struct{})
	var selectedPath string
	var cancelled bool
	app.chooseGameRootManually(done, &selectedPath, &cancelled)
	<-done
	if cancelled {
		app.appendLog("Game root not selected. Exiting.")
		app.closeApp()
	}

	if _, err := os.Stat(filepath.Join(selectedPath, "binaries")); os.IsNotExist(err) {
		if _, err := os.Stat(filepath.Join(selectedPath, "content")); os.IsNotExist(err) {
			choice := app.showChoiceDialogSync(
				app.mainWindow,
				app.msg("not_game_root_title"),
				fmt.Sprintf(app.msg("not_game_root_message"), selectedPath),
				app.msg("btn_choose_other"),
				app.msg("btn_cancel"),
			)
			if choice == 1 {
				app.appendLog("Game root not selected. Exiting.")
				app.closeApp()
			}
			app.initializePaths()
			return
		}
	}
	app.setGamePaths(selectedPath)
}

// changeGamePath сбрасывает сохранённые пути и запускает процедуру
// выбора игры заново. Нужна, когда авто-поиск нашёл не ту копию
// (например, на Linux с примонтированным Windows-разделом) и
// пользователю нужно перевыбрать вручную.
//
// Вызывается из UI-потока (пункт меню), поэтому pathsInitialized
// трогаем напрямую, без fyne.Do.
func (app *App) changeGamePath() {
	app.showConfirmDialog(
		app.msg("change_game_path_title"),
		app.msg("change_game_path_message"),
		func() {
			// Сбрасываем флаг и сохранённые пути, чтобы initializePaths
			// заново прошёл весь путь: autoFind → diskSearch → manual.
			app.pathsInitialized = false

			app.cfgMutex.Lock()
			app.cfg.ModsPath = ""
			app.cfg.GameRoot = ""
			app.cfgMutex.Unlock()
			app.saveConfigSafe()

			go func() {
				app.initializePaths()

				root, _ := app.getGameState()
				if root == "" {
					app.appendLogToFile("changeGamePath: cancelled by user")
					return
				}

				app.setGlobalDataDir()

				// gameRoot сменился: bundle-состояние нового корня может
				// отличаться от того, что записано в cfg.ModsGloballyEnabled.
				app.syncModsEnabledState()

				fyne.Do(func() {
					app.reloadAfterPathChange()
					app.appendLog(fmt.Sprintf("Game root changed to: %s", root))
				})
			}()
		},
	)
}

func findGameRootFrom(startDir string) string {
	dir := startDir
	for {
		if _, err := os.Stat(filepath.Join(dir, "binaries")); err == nil {
			return dir
		}
		if _, err := os.Stat(filepath.Join(dir, "content")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// isGameRoot проверяет, что в папке есть признаки корня Darktide.
// Используется autoFindGameRoot и внешними вызовами, чтобы не
// дублировать логику проверки.
func isGameRoot(path string) bool {
	if path == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(path, "binaries")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(path, "content")); err == nil {
		return true
	}
	return false
}

// autoFindGameRoot ищет установку Darktide в стандартных местах для
// текущей ОС. Возвращает пустую строку, если ничего не нашли —
// вызывающая сторона перейдёт к диалогу ручного выбора.
//
// Поддерживаем только Windows и Linux.
func autoFindGameRoot() string {
	var candidates []string

	switch runtime.GOOS {
	case "windows":
		candidates = []string{
			"C:\\Program Files (x86)\\Steam\\steamapps\\common\\Warhammer 40,000 DARKTIDE",
			"C:\\Program Files\\Steam\\steamapps\\common\\Warhammer 40,000 DARKTIDE",
			"D:\\SteamLibrary\\steamapps\\common\\Warhammer 40,000 DARKTIDE",
			"E:\\SteamLibrary\\steamapps\\common\\Warhammer 40,000 DARKTIDE",
			"F:\\SteamLibrary\\steamapps\\common\\Warhammer 40,000 DARKTIDE",
			"C:\\XboxGames\\Warhammer 40,000 Darktide\\Content",
		}

	case "linux":
		home, _ := os.UserHomeDir()
		candidates = []string{
			// Steam native
			filepath.Join(home, ".steam", "steam", "steamapps", "common", "Warhammer 40,000 DARKTIDE"),
			filepath.Join(home, ".steam", "root", "steamapps", "common", "Warhammer 40,000 DARKTIDE"),
			filepath.Join(home, ".local", "share", "Steam", "steamapps", "common", "Warhammer 40,000 DARKTIDE"),
			// Flatpak Steam
			filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", "data", "Steam", "steamapps", "common", "Warhammer 40,000 DARKTIDE"),
			filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", ".local", "share", "Steam", "steamapps", "common", "Warhammer 40,000 DARKTIDE"),
			// Snap Steam
			filepath.Join(home, "snap", "steam", "common", ".local", "share", "Steam", "steamapps", "common", "Warhammer 40,000 DARKTIDE"),
		}
	}

	for _, path := range candidates {
		if isGameRoot(path) {
			return path
		}
	}
	return ""
}

func (app *App) setGamePaths(gameRoot string) {
	app.cfgMutex.Lock()
	app.cfg.GameRoot = gameRoot
	app.cfgMutex.Unlock()
	modsPath := filepath.Join(gameRoot, "mods")

	if _, err := os.Stat(modsPath); os.IsNotExist(err) {
		choice := app.showChoiceDialogSync(
			app.mainWindow,
			app.msg("mods_not_found_title"),
			app.msg("mods_not_found_message"),
			app.msg("btn_yes_open_dml"),
			app.msg("btn_no_create_folder"),
		)
		if choice == 0 {
			u1, _ := url.Parse("https://www.nexusmods.com/warhammer40kdarktide/mods/19")
			u2, _ := url.Parse("https://www.nexusmods.com/warhammer40kdarktide/mods/8")
			_ = app.myApp.OpenURL(u1)
			_ = app.myApp.OpenURL(u2)
			if err := os.MkdirAll(modsPath, 0755); err != nil {
				app.appendLogToFile(fmt.Sprintf("Failed to create mods folder: %v", err))
				app.showInfoDialog(app.msg("window_error_title"), fmt.Sprintf("Failed to create mods folder: %v", err))
				app.closeApp()
			}
		} else {
			if err := os.MkdirAll(modsPath, 0755); err != nil {
				app.appendLogToFile(fmt.Sprintf("Failed to create mods folder: %v", err))
				app.showInfoDialog(app.msg("window_error_title"), fmt.Sprintf("Failed to create mods folder: %v", err))
				app.closeApp()
			}
		}
	}
	app.cfgMutex.Lock()
	app.cfg.ModsPath = modsPath
	app.cfgMutex.Unlock()

	app.saveConfigSafe()
	checks.SetModsDir(modsPath) // теперь checks видит новый путь
	app.setGameState(gameRoot, detectPatcherTypeWithRoot(gameRoot))
}

func (app *App) chooseGameRootManually(done chan struct{}, selectedPath *string, cancelled *bool) {
	fyne.Do(func() {
		dlg := dialog.NewFolderOpen(func(uri fyne.ListableURI, err error) {
			if err != nil || uri == nil {
				*cancelled = true
				close(done)
				return
			}
			*selectedPath = filepath.FromSlash(uri.Path())
			close(done)
		}, app.mainWindow)
		dlg.Resize(fyne.NewSize(FileDialogWidth, FileDialogHeight))
		dlg.Show()
	})
}

func (app *App) reloadAfterPathChange() {
	app.refreshModList()
	if app.btnToggle != nil {
		app.updateToggleButtonText(app.btnToggle)
	}
	app.updateDescriptionForMod(app.selectedModName)
	app.forceRefreshTable()

	if !app.pathsInitialized {
		app.pathsInitialized = true
		if !checks.FolderExists("base") || !checks.FolderExists("dmf") {
			app.appendLog("DML or DMF missing, prompting wizard")
			app.promptRunWizard()
		}
		app.ensureSortFiles()
	}
}

func (app *App) loadDataAfterInit() {
	app.cfgMutex.RLock()
	lang := app.cfg.Language
	modsPath := app.cfg.ModsPath
	freq := app.cfg.UpdateCheckFrequency
	initialSetupDone := app.cfg.InitialSetupDone
	app.cfgMutex.RUnlock()

	checks.SetTrashFunc(moveManyToTrash)

	checks.SetConfirmPermanentDeleteFunc(func(paths []string) bool {
		names := make([]string, len(paths))
		for i, p := range paths {
			names[i] = filepath.Base(p)
		}
		var listing string
		if len(names) <= 10 {
			listing = strings.Join(names, "\n")
		} else {
			listing = strings.Join(names[:10], "\n") +
				fmt.Sprintf("\n… и ещё %d", len(names)-10)
		}
		choice := app.showChoiceDialogSync(
			app.mainWindow,
			app.msg("trash_failed_title"),
			fmt.Sprintf(app.msg("trash_failed_confirm_permanent"), listing),
			app.msg("btn_delete_forever"),
			app.msg("btn_cancel"),
		)
		return choice == 0
	})

	checks.SetLanguage(lang)

	checks.InitGlobals(
		func(text string) { app.appendLog(text) },
		app.msg, // функция-геттер вместо указателя на map
		func(parent fyne.Window, header, msg string, opts ...string) int {
			return app.showChoiceDialogSync(parent, header, msg, opts...)
		},
		func(link string) {
			fyne.Do(func() { u, _ := url.Parse(link); app.myApp.OpenURL(u) })
		},
		modsPath,
		func(modName string) bool {
			return app.isModActive(modName)
		},
		// func() { fyne.Do(app.refreshModList) },
		func() { fyne.DoAndWait(app.refreshModList) }, // Дэдлок?
		func(key string) int64 {
			if info, ok := app.getCachedVersion(key); ok {
				return info.InstalledAt
			}
			return 0
		},
	)

	// setModActiveFunc — единая точка смены активности мода из checks.
	// Работает и на включение, и на выключение (второй аргумент).
	//
	// Реализация — тонкая обёртка над toggleModActive, но с переносом
	// в UI-поток: CheckDependencies вызывается из фоновой горутины
	// (runAllChecksInternal), а toggleModActive трогает виджеты
	// (filterModList, forceRefreshTable).
	checks.SetModActiveFunc(func(name string, active bool) bool {
		fyne.DoAndWait(func() {
			app.toggleModActive(name, active)
		})
		return true
	})

	// showChoiceDialogRows — многострочный вариант диалога выбора.
	// Регистрируется отдельно от showChoiceDialog (в InitGlobals),
	// потому что используется не везде, а только там, где кнопки
	// не влезают в одну строку (CheckDependencies).
	checks.SetShowChoiceDialogRowsFunc(
		func(parent fyne.Window, title, msg string, rows [][]string) int {
			return app.showChoiceDialogRowsSync(parent, title, msg, rows...)
		})

	if err := app.userNotes.Load(); err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to load user_notes.json: %v", err))
	}

	checks.SetUserNotesGetter(func(folder string) string {
		return app.userNotes.Get(folder)
	})

	checks.SetShowChoiceDialogRowsFunc(func(parent fyne.Window, title, msg string, rows [][]string) int {
		return app.showChoiceDialogRowsSync(parent, title, msg, rows...)
	})

	sorter.SetFolderExistsFunc(checks.FolderExists)
	sorter.SetListModFoldersFunc(checks.ListModFolders)
	// appendLogToFile не трогает UI и не вызывает fyne.Do — значит,
	// sorter может спокойно писать лог, пока app.loadOrderMutex держится
	// (runAllChecks вызывает sorter.CreateLoadOrderFromActive внутри него).
	sorter.SetLogFunc(app.appendLogToFile)
	sorter.SetSortMessages(app.msg("sort_ru_warning"), app.msg("sort_en_warning"))
	sorter.SetHeaderFunc(checks.WriteLoadOrderHeader)
	sorter.SetLogMessages(app.msg("log_create_mlot"), app.msg("log_mlot_created"))

	if err := checks.LoadExternalLists(FileNameMandatoryRules); err != nil {
		app.appendLog(app.msg("log_warn_moid_not_found") + ": " + err.Error())
	} else {
		app.cfgMutex.Lock()
		app.cfg.LastMandatoryRulesVersion = checks.GetExternalVersion()
		app.cfgMutex.Unlock()
		app.saveConfigSafe()
		app.appendLog(app.msg("log_succ_moid_found"))
	}
	sorter.SetMandatoryOrder(checks.GetMandatoryOrder())
	sorter.SetDependencies(convertDeps(checks.GetDependenciesFlat()))
	sorter.SetLoadOrderRules(checks.GetLoadOrderRules())

	if err := app.loadModDatabase(FileNameModDatabase); err != nil {
		app.modsMutex.Lock()
		app.modDatabase = []checks.ModDBEntry{}
		app.modsMutex.Unlock()
		app.appendLog(app.msg("log_mod_db_missing") + ": " + err.Error())
		app.cfgMutex.Lock()
		app.cfg.LastModDatabaseVersion = ""
		app.cfgMutex.Unlock()
	}
	app.modsMutex.RLock()
	dbSnapshot := app.modDatabase
	app.modsMutex.RUnlock()
	checks.SetModDatabase(dbSnapshot)

	if app.logFile != nil {
		app.cfgMutex.RLock()
		dbVer := app.cfg.LastModDatabaseVersion
		app.cfgMutex.RUnlock()

		app.appendLogToFile(fmt.Sprintf("Program version: %s", AppVersion))
		app.appendLogToFile(fmt.Sprintf(
			"mandatory_obsolete_incompatible_dependencies.json version: %s",
			checks.GetExternalVersion()))
		app.appendLogToFile(fmt.Sprintf("mod_database.json version: %s", dbVer))
	}
	sorter.LoadSortOrders(checks.GlobalDataDir())

	SetLauncherMessages(
		app.msg("launcher_ver_unknown"),
		app.msg("launcher_exe_not_found"),
		app.msg("launcher_root_not_found"),
	)
	SetLinuxLauncherMessages(
		app.msg("linux_wine_not_found"),
		app.msg("linux_xbox_not_supported"),
	)
	app.launchGameFunc = launchGame

	// Диагностика: одна строка в лог-файл, чтобы при разборе проблем
	// с путями сразу было видно, что определилось.
	gameRoot, patcher := app.getGameState()
	app.cfgMutex.RLock()
	modsPath = app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	app.appendLogToFile(fmt.Sprintf(
		"Init: GOOS=%s gameRoot=%q modsPath=%q patcher=%d",
		runtime.GOOS, gameRoot, modsPath, patcher,
	))

	app.syncModsEnabledState()

	fyne.Do(func() {
		app.reloadAfterPathChange()

		if app.btnToggle != nil {
			app.updateToggleButtonText(app.btnToggle)
		}

		if !initialSetupDone {
			app.performFirstRunSetup()
		}
	})

	if freq != "never" && app.shouldCheckUpdates() {
	}

	// registerNXMProtocol уже вызывается из main.go в шаге 6 фоновой
	// инициализации — здесь второй раз не нужно.

	// app.nxm.Start() // Есть уже в main.go: 306
}

// isLoggedIn возвращает кэшированное состояние авторизации.
// Дёшево — просто atomic.Load, без обращения к keyring.
// Вызывается из buildMainMenu (UI-поток) и обработчиков меню.
func (app *App) isLoggedIn() bool {
	return app.loggedIn.Load()
}

// refreshLoginState обращается к keyring и обновляет кэш.
// Единственный путь обновления флага из внешнего состояния keyring.
// Дорогостоящая операция — вызывать редко: старт, успешный
// token-exchange, логаут, провал refresh.
func (app *App) refreshLoginState() {
	_, err := getStoredToken(keyAccessToken)
	app.loggedIn.Store(err == nil)
}

func (app *App) getCachedVersion(key string) (ModVersionInfo, bool) {
	return app.versionCache.Get(key)
}

func (app *App) setCachedVersion(key string, info ModVersionInfo) {
	app.versionCache.Set(key, info)
}

func (app *App) getLatestVersion(key string) (string, bool) {
	return app.versionCache.GetLatest(key)
}

func (app *App) setLatestVersion(key string, version string) {
	app.versionCache.SetLatest(key, version)
}

func (app *App) profilesDir() string {
	return filepath.Join(filepath.Dir(configFilePath()), "profiles")
}

func (app *App) profilePath(name string) string {
	return filepath.Join(app.profilesDir(), name)
}

func (app *App) activeProfilePath() string {
	app.cfgMutex.RLock()
	active := app.cfg.ActiveProfile
	app.cfgMutex.RUnlock()
	return app.profilePath(active)
}

func (app *App) ensureProfileDir(name string) error {
	path := app.profilePath(name)
	return os.MkdirAll(path, 0755)
}

func (app *App) profileExists(name string) bool {
	path := app.profilePath(name)
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (app *App) initProfiles() {
	if err := os.MkdirAll(app.profilesDir(), 0755); err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to create profiles directory: %v", err))
		return
	}

	entries, err := os.ReadDir(app.profilesDir())
	if err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to read profiles directory: %v", err))
		return
	}
	var profileNames []string
	for _, e := range entries {
		if e.IsDir() {
			profileNames = append(profileNames, e.Name())
		}
	}

	if len(profileNames) == 0 {
		app.appendLogToFile("No profiles found. Creating default profile...")
		if err := app.createDefaultProfile(); err != nil {
			app.appendLogToFile(fmt.Sprintf("Failed to create default profile: %v", err))
			return
		}
		profileNames = append(profileNames, "Default")
		app.cfgMutex.Lock()
		app.cfg.ActiveProfile = "Default"
		app.cfgMutex.Unlock()
		app.saveConfigSafe()
	}

	app.cfgMutex.RLock()
	active := app.cfg.ActiveProfile
	app.cfgMutex.RUnlock()
	if active == "" || !app.profileExists(active) {
		app.cfgMutex.Lock()
		app.cfg.ActiveProfile = profileNames[0]
		app.cfgMutex.Unlock()
		app.saveConfigSafe()
	}

	app.cfgMutex.RLock()
	activeProfile := app.cfg.ActiveProfile
	app.cfgMutex.RUnlock()
	app.cleanupProfileRoot(app.profilePath(activeProfile))
	checks.SetProfileDataDir(app.activeProfilePath())
	app.appendLogToFile(fmt.Sprintf("Active profile: %s", activeProfile))
	app.updateSorterOutputPath()

	// Вылечиваем старые профили (переносим в них системные файлы)
	app.migrateOldProfiles()

	// Теперь, когда профиль точно создан и ActiveProfile установлен,
	// загружаем кэш версий и синхронизируем текущую версию программы.
	app.loadNexusVersionCache()
	app.syncVersionCache()

	// Запускаем проверку обновлений (теперь кэш уже содержит текущие версии)
	app.cfgMutex.RLock()
	freq := app.cfg.UpdateCheckFrequency
	app.cfgMutex.RUnlock()
	if freq != "never" && app.shouldCheckUpdates() {
		go app.checkSpecialUpdates()
	}

	fyne.Do(func() {
		app.refreshProfileList()
		app.refreshModList()
		app.filterModList()
		app.forceRefreshTable()
	})
}

func (app *App) createDefaultProfile() error {
	defaultPath := app.profilePath("Default")
	if err := os.MkdirAll(defaultPath, 0755); err != nil {
		return err
	}

	app.cfgMutex.RLock()
	modsSrc := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	modsDst := filepath.Join(defaultPath, "mods")
	// Игнорируемые папки не должны попасть в дефолтный профиль —
	// это могут быть гигабайты ассетов разработчика.
	ignoredSet := collectIgnoredAsSet(modsSrc)
	if err := filteredCopyPath(modsSrc, modsDst, ignoredSet); err != nil {
		return fmt.Errorf("failed to copy mods folder to profile: %w", err)
	}
	cleanupModsFolder(modsDst)

	srcLO := filepath.Join(modsSrc, FileNameLoadOrder)
	dstLO := filepath.Join(modsDst, FileNameLoadOrder)
	if _, err := os.Stat(srcLO); err == nil {
		if err := copyFile(srcLO, dstLO); err != nil {
			app.appendLogToFile(fmt.Sprintf("Failed to copy load order: %v", err))
		}
	}

	srcNV := filepath.Join(filepath.Dir(configFilePath()), FileNameNexusVersions)
	dstNV := filepath.Join(defaultPath, FileNameNexusVersions)
	if _, err := os.Stat(srcNV); err == nil {
		if err := copyFile(srcNV, dstNV); err != nil {
			app.appendLogToFile(fmt.Sprintf("Failed to copy nexus versions: %v", err))
		}
	}
	return nil
}

func (app *App) setGlobalDataDir() {
	exePath, err := os.Executable()
	if err != nil {
		app.appendLogToFile("Failed to get executable path: " + err.Error())
		return
	}
	globalDir := filepath.Dir(exePath)
	checks.SetGlobalDataDir(globalDir)
	app.appendLogToFile(fmt.Sprintf("Global data directory set to: %s", globalDir))
}

func (app *App) migrateGlobalFilesFromMods() {
	app.cfgMutex.RLock()
	modsPath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	exePath := app.getExePath()
	exeDir := filepath.Dir(exePath)

	hasModDB := fileExists(filepath.Join(modsPath, FileNameModDatabase))
	hasMandatory := fileExists(filepath.Join(modsPath, FileNameMandatoryRules))
	if !hasModDB && !hasMandatory {
		return
	}

	if !strings.HasPrefix(exeDir, modsPath) {
		globalDir := exeDir
		needCopy := false
		if hasModDB && !fileExists(filepath.Join(globalDir, FileNameModDatabase)) {
			needCopy = true
		}
		if hasMandatory && !fileExists(filepath.Join(globalDir, FileNameMandatoryRules)) {
			needCopy = true
		}
		if !needCopy {
			if hasModDB {
				os.Remove(filepath.Join(modsPath, FileNameModDatabase))
			}
			if hasMandatory {
				os.Remove(filepath.Join(modsPath, FileNameMandatoryRules))
			}
			app.appendLogToFile("Global files already exist in program directory. Duplicates removed from mods.")
			return
		}

		choice := app.showChoiceDialogSync(app.mainWindow,
			app.msg("migration_title"),
			app.msg("migration_message"),
			app.msg("migration_btn_move"),
			app.msg("btn_cancel"),
		)
		if choice != 0 {
			app.appendLogToFile("Migration cancelled.")
			return
		}

		if hasModDB {
			src := filepath.Join(modsPath, FileNameModDatabase)
			dst := filepath.Join(globalDir, FileNameModDatabase)
			if err := copyFile(src, dst); err != nil {
				app.appendLogToFile(fmt.Sprintf("Failed to copy %s: %v", FileNameModDatabase, err))
				return
			}
			app.appendLogToFile(fmt.Sprintf("Copied %s to %s", FileNameModDatabase, globalDir))
		}
		if hasMandatory {
			src := filepath.Join(modsPath, FileNameMandatoryRules)
			dst := filepath.Join(globalDir, FileNameMandatoryRules)
			if err := copyFile(src, dst); err != nil {
				app.appendLogToFile(fmt.Sprintf("Failed to copy %s: %v", FileNameMandatoryRules, err))
				return
			}
			app.appendLogToFile(fmt.Sprintf("Copied %s to %s", FileNameMandatoryRules, globalDir))
		}

		sortFiles := []string{"russian_sort_order.txt", "english_sort_order.txt"}
		for _, sf := range sortFiles {
			src := filepath.Join(modsPath, sf)
			if fileExists(src) {
				dst := filepath.Join(globalDir, sf)
				if err := copyFile(src, dst); err != nil {
					app.appendLogToFile(fmt.Sprintf("Failed to copy %s: %v", sf, err))
				} else {
					os.Remove(src)
					app.appendLogToFile(fmt.Sprintf("Copied %s to %s", sf, globalDir))
				}
			}
		}

		if hasModDB {
			os.Remove(filepath.Join(modsPath, FileNameModDatabase))
		}
		if hasMandatory {
			os.Remove(filepath.Join(modsPath, FileNameMandatoryRules))
		}

		app.setGlobalDataDir()
		if err := app.loadModDatabase(FileNameModDatabase); err == nil {
			app.modsMutex.RLock()
			dbSnapshot := app.modDatabase
			app.modsMutex.RUnlock()
			checks.SetModDatabase(dbSnapshot)
		}
		if err := checks.LoadExternalLists(FileNameMandatoryRules); err == nil {
			app.cfgMutex.Lock()
			app.cfg.LastMandatoryRulesVersion = checks.GetExternalVersion()
			app.cfgMutex.Unlock()
			app.saveConfigSafe()
		}
		sorter.SetMandatoryOrder(checks.GetMandatoryOrder())
		sorter.SetDependencies(convertDeps(checks.GetDependenciesFlat()))
		sorter.SetLoadOrderRules(checks.GetLoadOrderRules())
		app.appendLogToFile("Global files migration completed successfully.")
		return
	}

	app.appendLogToFile("Program is located inside the mods folder. Please choose a new location for the program and global files.")

	resultChan := make(chan string, 1)
	fyne.Do(func() {
		dlg := dialog.NewFolderOpen(func(uri fyne.ListableURI, err error) {
			if err != nil || uri == nil {
				resultChan <- ""
				return
			}
			resultChan <- filepath.FromSlash(uri.Path())
		}, app.mainWindow)
		dlg.Resize(fyne.NewSize(FileDialogWidth, FileDialogHeight))
		dlg.Show()
	})

	selectedPath := <-resultChan
	if selectedPath == "" {
		app.appendLogToFile("Migration cancelled (no folder selected).")
		app.showInfoDialog(app.msg("warning_title"), "Migration cancelled. Program and files remain in the mods folder.")
		return
	}

	targetDir := filepath.Join(selectedPath, "Servo-Modquisitor")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to create target directory: %v", err))
		app.showInfoDialog(app.msg("error_title"), fmt.Sprintf("Failed to create folder: %v", err))
		return
	}

	exeName := filepath.Base(exePath)
	targetExe := filepath.Join(targetDir, exeName)
	if err := copyFile(exePath, targetExe); err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to copy program: %v", err))
		app.showInfoDialog(app.msg("error_title"), fmt.Sprintf("Failed to copy program: %v", err))
		return
	}
	app.appendLogToFile(fmt.Sprintf("Program copied to %s", targetExe))

	if hasModDB {
		src := filepath.Join(modsPath, FileNameModDatabase)
		dst := filepath.Join(targetDir, FileNameModDatabase)
		if err := copyFile(src, dst); err != nil {
			app.appendLogToFile(fmt.Sprintf("Failed to copy %s: %v", FileNameModDatabase, err))
			return
		}
		app.appendLogToFile(fmt.Sprintf("Copied %s to %s", FileNameModDatabase, targetDir))
	}
	if hasMandatory {
		src := filepath.Join(modsPath, FileNameMandatoryRules)
		dst := filepath.Join(targetDir, FileNameMandatoryRules)
		if err := copyFile(src, dst); err != nil {
			app.appendLogToFile(fmt.Sprintf("Failed to copy %s: %v", FileNameMandatoryRules, err))
			return
		}
		app.appendLogToFile(fmt.Sprintf("Copied %s to %s", FileNameMandatoryRules, targetDir))
	}

	if hasModDB {
		os.Remove(filepath.Join(modsPath, FileNameModDatabase))
	}
	if hasMandatory {
		os.Remove(filepath.Join(modsPath, FileNameMandatoryRules))
	}

	msg := fmt.Sprintf(
		"Program and global files have been copied to:\n%s\n\n"+
			"Please close this program and run the new copy from the new location.\n"+
			"After that, you can safely delete the old program folder:\n%s",
		targetDir, exeDir,
	)
	app.showInfoDialog(app.msg("migration_success_title"), msg)
	app.appendLogToFile("Program and files copied to new location. Please restart from the new copy.")
}

func (app *App) refreshProfileList() {
	entries, err := os.ReadDir(app.profilesDir())
	if err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to read profiles: %v", err))
		return
	}
	names := []string{}
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}

	// UI-часть — только в главном потоке. Функция вызывается
	// из горутин (createProfile), из UI (switchProfileAsync) и из
	// initProfiles (внутри fyne.Do). Вложенный fyne.Do безопасен —
	// Fyne в v2.6+ обнаруживает UI-поток и исполняет синхронно.
	fyne.Do(func() {
		if app.profileSelect != nil {
			app.profileSelect.Options = names
			app.cfgMutex.RLock()
			active := app.cfg.ActiveProfile
			app.cfgMutex.RUnlock()
			if active != "" {
				app.profileSelect.SetSelected(active)
			} else if len(names) > 0 {
				app.profileSelect.SetSelected(names[0])
			}
			app.profileSelect.Refresh()
		}
	})
}

// switchProfile — обёртка без колбэка: используется там, где вызывающему
// всё равно, когда переключение завершится (обычный клик в выпадающем
// списке профилей).
func (app *App) switchProfile(name string) {
	app.switchProfileAsync(name, nil)
}

// switchProfileAsync переключает активный профиль и вызывает onDone в
// UI-потоке после того, как переключение завершено. onDone может быть nil.
//
// onDone гарантированно вызывается и при успешном переключении, и при
// раннем выходе (target совпадает с текущим или не существует) — чтобы
// вызывающий код, ожидающий завершения, не подвис.
//
// Порядок: колбэк регистрируется через fyne.Do ПОСЛЕ внутреннего
// fyne.Do, который обновляет UI, поэтому к моменту его выполнения
// cfg.ActiveProfile уже переключён, а интерфейс — перестроен.
func (app *App) switchProfileAsync(name string, onDone func()) {
	app.cfgMutex.RLock()
	current := app.cfg.ActiveProfile
	app.cfgMutex.RUnlock()
	if name == current || !app.profileExists(name) {
		if onDone != nil {
			onDone()
		}
		return
	}

	// Сохраняем отложенный порядок в UI-потоке.
	if app.orderDirty.Load() {
		app.saveCurrentOrder()
		app.orderDirty.Store(false)
		app.stopBlinkSaveButton()
		app.updateTableBorder()
	}

	go func() {
		if onDone != nil {
			defer fyne.Do(onDone)
		}

		// Показываем инфинитный прогресс, чтобы пользователь видел,
		// что программа не зависла, а активно работает с файлами.
		// Кнопку отмены НЕ даём: смена профиля — атомарная операция
		// (staging → rename), прерывание в середине оставит игру
		// в нерабочем состоянии.
		_, closeDialog := app.showInfiniteProgressDialog(
			app.msg("profile_switch_title"),
			app.msg("profile_switch_message"),
			false,
		)
		defer closeDialog()

		// 1. Синхронизируем активный профиль из game/mods (атомарно).
		if err := app.syncActiveProfileFromGame(); err != nil {
			app.appendLogToFile(fmt.Sprintf("switchProfile: sync failed: %v", err))
			return
		}

		app.cfgMutex.RLock()
		gamePath := app.cfg.ModsPath
		app.cfgMutex.RUnlock()

		// 2. Копируем целевой профиль в staging (с фильтром ignored).
		srcMods := filepath.Join(app.profilePath(name), "mods")
		staging := gamePath + ".staging"
		_ = os.RemoveAll(staging)

		// Ignored-папки не должны попасть в новое game/mods даже
		// если они зачем-то оказались в профиле. Объединяем ignored
		// из game и из профиля — так мы ещё и не «воскресим» старую
		// копию из профиля под тем же именем, что теперь ignored в игре.
		ignoredSet := collectIgnoredAsSet(gamePath)
		for n := range collectIgnoredAsSet(srcMods) {
			ignoredSet[n] = true
		}
		if err := filteredCopyPath(srcMods, staging, ignoredSet); err != nil {
			_ = os.RemoveAll(staging)
			app.appendLogToFile(fmt.Sprintf("switchProfile: copy to staging: %v", err))
			return
		}

		// 2.5. Переносим ignored из game/mods в preserved (rename, O(1)).
		// Делаем ДО удаления старой game/mods — иначе они улетят в корзину.
		preserved, _, err := app.preserveIgnoredForSwap(gamePath)
		if err != nil {
			_ = os.RemoveAll(staging)
			app.appendLogToFile(fmt.Sprintf("switchProfile: preserve ignored: %v", err))
			return
		}

		// 3. Убираем старую game/mods в корзину (без ignored — их уже нет).
		if _, err := os.Stat(gamePath); err == nil {
			if err := app.RemoveDirWithTrashFallback(gamePath, "mods"); err != nil {
				_ = os.RemoveAll(staging)
				app.rollbackPreserved(gamePath, preserved)
				app.appendLogToFile(fmt.Sprintf("switchProfile: trash game/mods: %v", err))
				return
			}
		}

		// 4. Ставим staging на место.
		if err := os.Rename(staging, gamePath); err != nil {
			app.rollbackPreserved(gamePath, preserved)
			app.appendLogToFile(fmt.Sprintf("switchProfile: rename staging: %v", err))
			return
		}

		// 4.1. Возвращаем ignored обратно в game/mods.
		if err := app.restorePreservedAfterSwap(gamePath, preserved); err != nil {
			app.appendLogToFile(fmt.Sprintf("switchProfile: restore preserved: %v", err))
		}

		// 4.2. Раскладываем системные файлы (DLL, tools, bat) из профиля в игру
		app.restoreSystemFilesFromProfile(app.profilePath(name))

		// 4.3. Принудительно сбрасываем debounce ДО смены профиля.
		// Иначе отложенный таймер запишет данные в файл УЖЕ НОВОГО
		// профиля, а данные в памяти относятся к старому.
		// flush вызываем здесь, пока cfg.ActiveProfile ещё указывает
		// на старый профиль.
		app.flushNexusVersionCache()

		// 5. Кэш версий нового профиля.
		tempCache := NewVersionCache(nil)
		tempCache.LoadFromProfile(app.profilePath(name))
		newCache := tempCache.Snapshot()

		app.cfgMutex.Lock()
		app.cfg.ActiveProfile = name
		app.versionCache.ReplaceAll(newCache)
		app.cfgMutex.Unlock()

		// Сразу после смены профиля взводим debounce-запись.
		// Это закроет окно, в котором параллельный вызов
		// saveNexusVersionCache (например, из enrichModFromNexus
		// после завершения timer'а 1.5s) мог бы записать данные
		// нового профиля в файл СТАРОГО.
		//
		// Дополнительно: если до этого уже был взведён таймер
		// под старым профилем — мы его гасим через flush (см. шаг
		// 4a выше), а теперь взводим новый под новым профилем.
		app.saveNexusVersionCache()

		app.saveConfigSafe()
		checks.SetProfileDataDir(app.activeProfilePath())
		app.updateSorterOutputPath()

		// 6. Только сигнатура. saveCurrentOrder здесь НЕ вызываем:
		//    load order нового профиля уже лежит в <profile>/mods/ и был скопирован в game/mods шагом 2. Если бы мы вызвали saveCurrentOrder, он бы перезаписал его списком app.allMods из СТАРОГО профиля.
		app.updateProfileSyncSignature()

		fyne.Do(func() {
			app.refreshProfileList()
			app.refreshModList()
			app.orderDirty.Store(false)
			app.stopBlinkSaveButton()
			app.updateTableBorder()
			app.filterModList()
			app.forceRefreshTable()
			app.appendLogToFile(fmt.Sprintf("Switched to profile: %s", name))
			if app.profileSelect != nil {
				app.profileSelect.SetSelected(name)
			}
		})
	}()
}

func (app *App) createProfile(name string, copyFrom string) error {
	if name == "" {
		return fmt.Errorf("profile name cannot be empty")
	}
	if app.profileExists(name) {
		return fmt.Errorf("profile '%s' already exists", name)
	}
	if err := app.ensureProfileDir(name); err != nil {
		return err
	}

	if copyFrom != "" && app.profileExists(copyFrom) {
		src := app.profilePath(copyFrom)
		dst := app.profilePath(name)
		if err := copyPath(src, dst); err != nil {
			return fmt.Errorf("failed to copy from '%s': %w", copyFrom, err)
		}
		app.cleanupProfileRoot(app.profilePath(name))
	} else {
		modsPath := filepath.Join(app.profilePath(name), "mods")
		if err := os.MkdirAll(modsPath, 0755); err != nil {
			return err
		}

		// Создаём маркер для чистого профиля
		markerPath := filepath.Join(app.profilePath(name), CleanProfileMarker)
		_ = os.WriteFile(markerPath, []byte("This profile is intentionally clean.\n"), 0644)
		emptyPath := filepath.Join(modsPath, FileNameLoadOrder)
		if err := os.WriteFile(emptyPath, []byte(""), 0644); err != nil {
			app.appendLogToFile(fmt.Sprintf("Failed to create empty load order: %v", err))
		}
		emptyCache := map[string]ModVersionInfo{}
		data, _ := json.MarshalIndent(emptyCache, "", "\t")
		if err := os.WriteFile(filepath.Join(app.profilePath(name), FileNameNexusVersions), data, 0644); err != nil {
			app.appendLogToFile(fmt.Sprintf("Failed to create empty nexus_versions.json: %v", err))
		}
	}

	app.appendLogToFile(fmt.Sprintf("Created profile: %s", name))
	app.refreshProfileList()
	return nil
}

func (app *App) cleanupProfileRoot(profilePath string) {
	path := filepath.Join(profilePath, FileNameLoadOrder)
	if _, err := os.Stat(path); err == nil {
		if err := os.Remove(path); err != nil {
			app.appendLogToFile(fmt.Sprintf("Failed to remove legacy load order file from profile root: %v", err))
		} else {
			app.appendLogToFile(fmt.Sprintf("Removed legacy load order file from profile root: %s", path))
		}
	}
}

func (app *App) deleteProfile(name string) error {
	if name == "Default" {
		return fmt.Errorf("cannot delete default profile")
	}
	if !app.profileExists(name) {
		return fmt.Errorf("profile '%s' does not exist", name)
	}
	app.cfgMutex.RLock()
	current := app.cfg.ActiveProfile
	app.cfgMutex.RUnlock()
	if name == current {
		return fmt.Errorf("cannot delete active profile")
	}
	if err := app.RemoveDirWithTrashFallback(app.profilePath(name), name); err != nil {
		return err
	}
	app.appendLogToFile(fmt.Sprintf("Deleted profile: %s", name))
	return nil
}

func (app *App) renameProfile(oldName, newName string) error {
	if oldName == "Default" {
		return fmt.Errorf("cannot rename default profile")
	}
	if !app.profileExists(oldName) {
		return fmt.Errorf("profile '%s' does not exist", oldName)
	}
	if app.profileExists(newName) {
		return fmt.Errorf("profile '%s' already exists", newName)
	}
	oldPath := app.profilePath(oldName)
	newPath := app.profilePath(newName)
	if err := os.Rename(oldPath, newPath); err != nil {
		return err
	}
	app.cfgMutex.RLock()
	current := app.cfg.ActiveProfile
	app.cfgMutex.RUnlock()
	if current == oldName {
		app.cfgMutex.Lock()
		app.cfg.ActiveProfile = newName
		app.cfgMutex.Unlock()
		app.saveConfigSafe()
	}
	app.appendLogToFile(fmt.Sprintf("Renamed profile: %s -> %s", oldName, newName))
	app.refreshProfileList()
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// syncModToProfile копирует одну папку мода из игровой папки в активный
// профиль. Дешевле полного syncProfileFromGame (который копирует все
// моды разом) — используется после установки одного мода через Nexus.
//
// Если папка уже есть в профиле — удаляется перед копированием, чтобы
// не осталось «хвостов» от старой версии (файлы, которых нет в новой,
// но которые сохранились бы при простой перезаписи).
//
// Ограничение: копируется ровно один мод. Для архивов с несколькими
// модами внутри вызывающий должен пройти по списку и вызвать функцию
// для каждого — либо воспользоваться syncProfileFromGame.
func (app *App) syncModToProfile(modName string) {
	if modName == "" {
		return
	}
	// Жёсткий guard: ignored-папка не синкается в профиль ни по какому
	// пути. Даже если установка как-то прошла мимо main-логики
	// (например, drop папки с .smqignore), в профиль её не пустим.
	if checks.IsIgnoredFolder(modName) {
		app.appendLogToFile(fmt.Sprintf(
			"syncModToProfile: skipping ignored folder %q", modName))
		return
	}
	profilePath := app.activeProfilePath()
	if profilePath == "" {
		app.appendLogToFile("syncModToProfile: no active profile to sync")
		return
	}

	app.cfgMutex.RLock()
	src := filepath.Join(app.cfg.ModsPath, modName)
	app.cfgMutex.RUnlock()

	if _, err := os.Stat(src); err != nil {
		app.appendLogToFile(fmt.Sprintf("syncModToProfile: source %s not found: %v", src, err))
		return
	}

	dst := filepath.Join(profilePath, "mods", modName)
	// Удаляем старую версию, чтобы не оставить устаревших файлов.
	if _, err := os.Stat(dst); err == nil {
		if err := os.RemoveAll(dst); err != nil {
			app.appendLogToFile(fmt.Sprintf("syncModToProfile: failed to remove old %s: %v", dst, err))
			return
		}
	}

	if err := copyPath(src, dst); err != nil {
		app.appendLogToFile(fmt.Sprintf("syncModToProfile: failed to copy %s -> %s: %v", src, dst, err))
		return
	}
	app.appendLogToFile(fmt.Sprintf("Mod %s synced to profile.", modName))
}

func (app *App) getExePath() string {
	exe, _ := os.Executable()
	return exe
}

func cleanupModsFolder(path string) {
	unwanted := []string{
		FileNameModDatabase,
		FileNameMandatoryRules,
		AppName + ".exe",
	}
	for _, f := range unwanted {
		toRemove := filepath.Join(path, f)
		if _, err := os.Stat(toRemove); err == nil {
			if err := os.Remove(toRemove); err != nil {
				// ignore
			}
		}
	}
}

func (app *App) updateSorterOutputPath() {
	app.cfgMutex.RLock()
	activeProfile := app.cfg.ActiveProfile
	modsPath := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	if activeProfile != "" {
		sorter.SetLoadOrderOutputPath(filepath.Join(app.profilePath(activeProfile), "mods", FileNameLoadOrder))
	} else {
		sorter.SetLoadOrderOutputPath(filepath.Join(modsPath, FileNameLoadOrder))
	}
}

// syncLoadOrderToGameLocked копирует mod_load_order.txt из активного
// профиля в игровую папку. Вызывающий ОБЯЗАН держать app.loadOrderMutex.
func (app *App) syncLoadOrderToGameLocked() {
	app.cfgMutex.RLock()
	profile := app.cfg.ActiveProfile
	mods := app.cfg.ModsPath
	app.cfgMutex.RUnlock()
	src := filepath.Join(app.profilePath(profile), "mods", FileNameLoadOrder)
	dst := filepath.Join(mods, FileNameLoadOrder)
	if err := copyFile(src, dst); err != nil {
		app.appendLogToFile(fmt.Sprintf("Failed to copy load order to game folder: %v", err))
	} else {
		app.appendLogToFile("Load order synced to game folder")
	}
}

// performFirstRunSetup помечает первичную настройку завершённой и
// запускает мастер установки. Единственное место, откуда мастер
// стартует автоматически — так первичный запуск остаётся линейным
// и предсказуемым.
func (app *App) performFirstRunSetup() {
	app.cfgMutex.Lock()
	app.cfg.InitialSetupDone = true
	app.cfgMutex.Unlock()
	app.saveConfigSafe()

	go app.runWizard(false)
}

func (app *App) shouldCheckUpdates() bool {
	app.cfgMutex.RLock()
	freq := app.cfg.UpdateCheckFrequency
	lastStr := app.cfg.LastUpdateCheck
	app.cfgMutex.RUnlock()

	if freq == "never" {
		return false
	}

	// Если выбрано "при каждом запуске" - проверяем всегда
	if freq == "every_start" {
		return true
	}

	if lastStr == "" {
		return true
	}

	last, err := time.Parse(time.RFC3339, lastStr)
	if err != nil {
		return true
	}

	now := time.Now()
	switch freq {
	case "weekly":
		return now.Sub(last) >= 7*24*time.Hour
	case "monthly":
		return now.After(last.AddDate(0, 1, 0))
	case "yearly":
		return now.After(last.AddDate(1, 0, 0))
	}
	return true
}

// getGameState возвращает согласованный снимок gameRoot+patcherType.
// Читать их парой вне блокировки нельзя: setGamePaths меняет оба
// поля, и UI может увидеть «старый root + новый patcher».
func (app *App) getGameState() (string, PatcherType) {
	app.gameRootMutex.RLock()
	defer app.gameRootMutex.RUnlock()
	return app.gameRoot, app.patcherType
}

func (app *App) setGameState(root string, patcher PatcherType) {
	app.gameRootMutex.Lock()
	app.gameRoot = root
	app.patcherType = patcher
	app.gameRootMutex.Unlock()
}

// pickBaseTheme возвращает базовую тему по строковому идентификатору
// из конфига. Используется для построения CustomTheme: для имён,
// которые пользователь не переопределил, цвета берутся отсюда.
func pickBaseTheme(name string) fyne.Theme {
	switch name {
	case "light":
		return &themes.ForcedLightTheme{}
	case "highcontrast":
		return &themes.HighContrastTheme{}
	default:
		return &themes.ForcedDarkTheme{}
	}
}

// bringToFront поднимает главное окно на передний план. Вызывать
// перед показом любого диалога, чтобы пользователь его увидел, даже
// если сейчас он в браузере или другом приложении.
func (app *App) bringToFront() {
	app.cfgMutex.RLock()
	enabled := app.cfg.AutoFocusEnabled()
	app.cfgMutex.RUnlock()
	if !enabled {
		return
	}
	bringWindowToFront(app.mainWindow)
}

// AutoFocusEnabled — поднимать ли окно на передний план при показе
// диалогов. Дефолт: включено (nil трактуется как «да»), чтобы
// поведение совпадало с тем, что было до появления настройки.
func (c Config) AutoFocusEnabled() bool {
	return c.AutoFocusWindow == nil || *c.AutoFocusWindow
}

// AutoConfirmDownloadEnabled — пропускать ли диалог подтверждения
// скачивания. Дефолт: выключено — пользователь должен явно
// согласиться.
func (c Config) AutoConfirmDownloadEnabled() bool {
	return c.AutoConfirmDownload != nil && *c.AutoConfirmDownload
}

// RemoveDirWithTrashFallback перемещает директорию в системную корзину.
// Если корзина недоступна (нет утилиты, cross-volume, файл занят) —
// спрашивает пользователя и при подтверждении удаляет навсегда.
//
// ВНИМАНИЕ: вызывает showChoiceDialogSync, поэтому вызывать ТОЛЬКО из
// фоновой горутины. Возвращает ошибку, если пользователь отменил.
func (app *App) RemoveDirWithTrashFallback(path, what string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}

	if err := moveToTrash(path); err == nil {
		app.appendLogToFile(fmt.Sprintf("Moved to trash: %s", path))
		return nil
	} else {
		app.appendLogToFile(fmt.Sprintf("Trash failed for %s: %v", path, err))

		choice := app.showChoiceDialogSync(
			app.mainWindow,
			app.msg("trash_failed_title"),
			fmt.Sprintf(app.msg("trash_failed_text"), what, err.Error()),
			app.msg("btn_delete_forever"),
			app.msg("btn_cancel"),
		)
		if choice != 0 {
			return fmt.Errorf("user cancelled")
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
		app.appendLogToFile(fmt.Sprintf("Permanently deleted: %s", path))
		return nil
	}
}

// migrateOldProfiles проходит по старым профилям (без маркера CleanProfileMarker)
// и, если в них нет системных файлов (DLL, tools), копирует их из игры.
// Это защищает от ситуации, когда пользователь обновился с прошлой версии,
// создал чистый профиль (который удалил файлы из игры), а затем вернулся в старый,
// где этих файлов никогда не было.
func (app *App) migrateOldProfiles() {
	gameRoot, _ := app.getGameState()
	if gameRoot == "" {
		return
	}

	// Если в игре нет mod_loader или tools, значит, мигрировать нечего
	hasGameFiles := fileExists(filepath.Join(gameRoot, "binaries", "mod_loader")) ||
		fileExists(filepath.Join(gameRoot, "tools"))

	if !hasGameFiles {
		return
	}

	entries, err := os.ReadDir(app.profilesDir())
	if err != nil {
		return
	}

	migratedCount := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		profileName := e.Name()
		profilePath := app.profilePath(profileName)

		// 1. Пропускаем чистые профили (у них есть маркер)
		if fileExists(filepath.Join(profilePath, CleanProfileMarker)) {
			continue
		}

		// 2. Пропускаем профили, у которых уже есть системные файлы
		if fileExists(filepath.Join(profilePath, "binaries", "mod_loader")) {
			continue
		}

		// 3. Это старый профиль — стягиваем в него файлы из игры
		app.appendLogToFile(fmt.Sprintf("Migrating system files to old profile: %s", profileName))
		app.copySystemFilesToProfile(profilePath)
		migratedCount++
	}

	if migratedCount > 0 {
		app.appendLogToFile(fmt.Sprintf("Successfully migrated system files to %d old profiles.", migratedCount))
	}
}
