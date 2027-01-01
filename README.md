## Custom Build (VoronBrothers)

<p align="center">
  <img src="docs/ollama-logo.svg" alt="ollama llama logo" width="120"/>
</p>

Форк Ollama для многочасовой агентной работы в tmux: агент с полным доступом к системе (риски на пользователе; ограничение доступа — `Shift+Tab`).

**Версия:** `0.41.0-voron-01012027` (upstream-база `v0.41.0-rc2` + 4 коммита, tip `f612236ef`). Мердж upstream: 2027-01-01 (53 коммита: gemma4 tool-call грамматика, `app/` нативные окна, agent follow-ups/worktrees, CUDA-ядра как machine code, `ollama run -x` рендерер). Предыдущие мерджи: 2026-12-17 — v0.40.23 (qwen tool-call parsers, openai/anthropic tool-name resolution); форк хранит soft-fail **всегда** для битых qwen tool-call — см. `VORON-RUNBOOK.md §2.5`.

> **Сборка и установка.** Бинарники с ollama.com форк не включает. Сборка — **всегда всех трёх** (`ollama`, `lama`, `bee`) скриптом [`scripts/voron-build.sh`](scripts/voron-build.sh): сам определяет версию `<upstream>-voron-<DDMMYYYY>`, `-tags sqlite_fts5`, ldflags, бэкапы, атомарная подмена (`mv`, не `cp`). Версионирование и ручной вариант — в [VORON-RUNBOOK.md](VORON-RUNBOOK.md).
>
> ⚠️ Это сборка **Go-бинарников**. Сборка **llama.cpp** (`.so` + `llama-server`) переключается отдельно, без пересборки Go — через `OLLAMA_WHERE_IS_MY_LLAMA_CPP` (см. RUNBOOK §7): сейчас `~/.ollama/llama-b13792` (активна в `~/.ollama/env`), каталог должен быть читаем юзером `ollama`.

### Поведение по умолчанию

- **Thinking:** если уровень не задан явно — `medium`. Уровни: `auto / on / off / low / medium / high / max` (`/think`); постоянный — `/think-forever <level>`.
- **Полный доступ к инструментам** по умолчанию (без подтверждений); режим проверки — `Shift+Tab`.
- **Очередь промптов:** сообщения подряд во время генерации — `queued (N)`, обрабатываются по одному.

### Авто-создание при первом запуске сервера

Только если не существует, никогда не перезаписывают: `~/.ollama/env` (справочник, все закомментированы), `providers.json` (шаблон, `YOUR_API_KEY_HERE`), `external_system_prompt.md` (EN), `chats/`, `knowledge/`, `agent/` (`rc.sh` + `history`, при первом `bash`), `subagent/` (`rc.sh` + `history` + `chats_subagent/`, при первом `bee`), `external_prompts/<provider>/<model>.md` + `README.md`.

### CLI: `run` устарел → `chat`

- `ollama run …` — депрекация: печатает «вызов устарел», чат не стартует.
- `ollama chat MODEL [PROMPT]` — чат без доступа к системе; флаги `run` (`--think`, `--format`, `--insecure`, `--keepalive`, `--runner` и др.). One-shot: `echo "2+2?" | ollama chat proxyapi/perplexity/sonar` (proxy-модели — через `/api/chat`).
- `/add <пути...>` — текстовые файлы и **PDF с копируемым текстом** (`pdftotext`, нужен `poppler-utils`) или папки (верхний уровень). Изображения — только путём текстом для vision-моделей.

### Быстрый запуск TUI: `lama`

Отдельный бинарник для мгновенного TUI без приветственного меню: `lama` (модель из `LAMA_MODEL`) / `lama llama3` (аргумент). `LAMA_MODEL` **обязательна** (встроенного дефолта нет; приоритет `~/.ollama/env` > process env > `/etc/ollama/env`). Собирается только вместе с остальными — `scripts/voron-build.sh` (отдельный билд быстро устаревает, прецедент 08.11).

### TUI через CLI: `ollama tui`

Полноценный agent-TUI (bubbletea + инструменты) из `ollama`; модель — явно в аргументе. Для пайплайнов/tmux:

```bash
ollama tui lama 'продолжи работу'   # промпт авто-отправляется через ~1с
ollama tui bread                   # model not found → stderr + exit 1
ollama stop; ollama tui lama 'контекст в /home/voron/.ollama/chats/123.json'
```

### Управляющие команды: `stop`, `ps`

`ollama stop` / `stop all` — выгрузить все модели; `stop 1` — по номеру из `ps`; `stop <name>` — по имени. `ollama ps` — список с порядковым номером (`#`).

### Инструменты агента

По умолчанию: `bash`, `bash_long`, `read`, `edit`, `write`, `new_context`, `alarm`, `hibernate`; мультимодальным — `view_image`, `screenshot`, `zoom`, `click`, `windows`, `focus_window`, `hover`, `type`, `key`, `scroll`, `drag`, а с capability `video` — `view_video`. Всегда: `knowledge_search` (RAG), `search_files` (rg; гейт `OLLAMA_AGENT_TOOL_SEARCH_FILES`, дефолтный `limit` — `OLLAMA_AGENT_SEARCH_FILES_DEFAULT_LIMIT=25`). Опционально: `skill`, `web_search` / `web_fetch`, MCP, `delegate`. Отключение: `OLLAMA_AGENT_DISABLE_SHELL`, `…_DISABLE_WEBSEARCH`, `…_DISABLE_DELEGATE`, `…_DISABLE_NEW_CONTEXT`; `alarm`/`hibernate` — `OLLAMA_AGENT_TOOL_ALARM` / `…_TOOL_HIBERNATE` (`1`=вкл, `0`=выкл, дефолт вкл).

**`view_video`** (capability `video`, `ffmpeg` в PATH): запись экрана `ffmpeg x11grab` (по умолчанию 2 с @ 5 fps) или файл (`mp4`/`webm`/`avi`) как реальный `input_video` в llama.cpp mtmd (`--video-fps`, resampling на сервере). В контексте — только последний ролик. Гейт `OLLAMA_AGENT_TOOL_VIEW_VIDEO` (дефолт вкл; для не-видео моделей скрыт); `OLLAMA_AGENT_VIDEO_FPS=5`, `OLLAMA_AGENT_VIDEO_DURATION_SEC=2`.

**Image flood guard:** `view_image` — только у последних N img-сообщений (дефолт 8, `0`=выкл); старые → `[image removed from history]` (файлы на диске остаются, пересмотр через `view_image`). `OLLAMA_AGENT_MAX_HISTORY_IMAGES` (сейчас 500 в `~/.ollama/env`).

**Длинные забеги** (инцидент 2026-12-10): stall watchdog + retry (`OLLAMA_AGENT_STALL_TIMEOUT_SEC=600`, `OLLAMA_AGENT_STALL_RETRIES=2` — только пока не получен ни один чанк; отмена юзера/TUI не ретраится); image-token charge `OLLAMA_AGENT_EST_IMAGE_TOKENS=512` в оценке компакции (preflight/post — только текст); downscale `view_image` до `OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM=1568` (JPEG q85; `0`=оригинал; per-call `preserve=true`/`max_dim`).

**Точные клики:** модель — только нормализованные `x_norm/y_norm` (0..1); инструмент пересчитывает в пиксели по `xdotool getdisplaygeometry`. `screenshot` — PNG через `ffmpeg x11grab` (`OLLAMA_AGENT_SCREENSHOT_MAX_DIM=1920`); `zoom` — свежий native crop (upscale 1–4, cap `OLLAMA_AGENT_ZOOM_MAX_DIM=1920`); `click` — `xdotool mousemove`+`click` с одобрением, фокус окна (`OLLAMA_AGENT_CLICK_FOCUS_FIRST`), verify-скриншот (`OLLAMA_AGENT_CLICK_VERIFY`, settle `OLLAMA_AGENT_CLICK_SETTLE_MS=400`). Pointer-инструменты (`windows`/`focus_window`/`hover`/`type`/`key`/`scroll`/`drag`, гейт `OLLAMA_AGENT_TOOL_POINTER`) — только vision/video-модели с `xdotool`/`wmctrl`. Workflow: `windows` → `focus_window` → `screenshot` → `zoom` → `hover` → `click` → проверка. Точность на 100% не гарантирована — vision-модель может локализовать неточно.

`edit` устойчив к пробельным расхождениям: если `old_text` не найден точно, но ближайшее место (≥90% Similarity) отличается только отступами в конце строк — правка применяется автоматически; неоднозначные варианты отклоняются.

### `new_context` — самосброс контекста моделью

`new_context(message)` очищает историю диалога и сразу отправляет указанное сообщение как первое нового контекста; текущий прогон завершается, оставшиеся вызовы из батча не выполняются. Выключение: `OLLAMA_AGENT_DISABLE_NEW_CONTEXT=1`. **Предупреждение перед компакцией:** за ~8k токенов до порога (один раз на эпизод) модели вставляется user-сообщение — сохранить нужное на диск и вызвать `new_context` или дождаться компакции; без инструмента — укороченный вариант. Выключение: `OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT=0`.

### `alarm` — будильник

`alarm(message, delay_minutes)`: сообщение себе + задержка; прогон завершается, таймер живёт на стороне TUI; через N минут сообщение возвращается как новое user-message. Безопасная доставка: занят агент → откладывание на 2 с, повтор до освобождения. `OLLAMA_AGENT_TOOL_ALARM` (`1`=вкл, `0`=выкл).

### `hibernate` — гибернация

`hibernate(wake_note, wake_after_minutes, wake_in_tmux?)`: снапшот в `~/.ollama/hibernate/<id>.json`, демон выгружает раннер (`[hibernated]` в `ollama ps`), detached-watcher (setsid — переживает смерть TUI) перезапускает `ollama tui <модель> "<распарсенная заметка>"` в tmux-сессии `hibernate-<ГГГГ-ММ-ДД-ЧЧ-ММ-МКС>` (если `wake_in_tmux=true`, иначе фон). Отмена: `ollama hibernate-cancel [ID|all]`. Снапшоты потребляются при пробуждении; TTL-свип 7 дней. `wake_after_minutes`: >0 — ждать; `0` — ASAP; <0 — без автовозбуждения. `OLLAMA_AGENT_TOOL_HIBERNATE`.

### Личная shell-профиль агента

`bash` / `bash_long` по умолчанию — в личном профиле: `~/.ollama/agent/rc.sh` (sourc-ится перед каждой командой) + `~/.ollama/agent/history` (append-only, `[YYYY-MM-DD HH:MM] <команда>`; многострочные схлопываются). **Alias promotion:** `alias` из `rc.sh` конвертируются в одноимённые функции (alias не раскрывается в `bash -c`); имена с дефисами пропускаются. Выключение: `OLLAMA_BASH_PERSONAL=off|no|0|false`.

### Под-агенты: `delegate` + `bee`

`delegate` запускает под-агентов как живые tmux-сессии (бинарник `bee`): `spawn`, `list`, `status`, `models`, `output`, `stop`, `feed`, `pause`/`resume`.

- **Мозг** — аргумент `model` в spawn; единый источник `envconfig.BeeBrain()` (обязательная `BEE_AGENT_MODEL`, fallback'а нет), отдельно от `LAMA_MODEL`. Guard: модель ни в providers, ни локально → явная ошибка.
- **Инструменты:** `run_command` (персистентный bash, `timeout` 60–900, дефолт 120; прогресс каждые 10 с, префикс `[Time: … | Duration: …]`), `read`/`write`/`edit` — прямые file-инструменты. Бюджет: 300 tool-loop итераций на запрос.
- **Автосохранение:** `bee` пишет JSON-снапшоты ПОЛНОЙ сессии в `~/.ollama/subagent/chats_subagent/<ts>-delegate.json` — каждые 10 tool calls, на DONE и при выходе (все аргументы + результат до 8 KB, поправки супервизора, финальный ответ).
- **Статус — всегда явный** (state-файл `/tmp/bee-state/<session>.json`, heartbeat 5 с): `▶ WORKING` / `✅ FINISHED` / `🛑 STALLED` / `💀 DEAD` / `❌ FAILED` / `⛔ STOPPED` / `⏸ PAUSED` / `⚠️ ORPHANED` / `👻 GHOST`. `output` — `⏳ AGENT IS STILL WORKING` / `✅ AGENT HAS FINISHED` / `❌ AGENT IS NOT RUNNING`.
- **Почему раньше «вылетали»:** `kill 0` на таймауте убивал process group вместе с `bee` (теперь шелл — в собственной группе, `Setpgid`); самоубийственные команды (`tmux kill-server`, `killall tmux`, `pkill -f tmux`, `kill 0`) отклоняются (`bee/guard.go`).
- **Ghost sweep и session-wide stop:** setsid-мозг переживает смерть tmux — источник истины — `/proc/<pid>/environ` (`BEE_STATE`/`BEE_SESSION`), `findGhosts()` находит живые мозги и adopt'ит в реестр (`ORPHANED`/`GHOST`), `stop` снимает дерево процессов до убийства сессии и бьёт process group / session leader (zombie-safe `procAlive()`).

### TUI: индикатор "Working"

Пока модель активна: `○ Working [thinking ↓ 150]`, `● Working [bash]`, `◉ Working [out ↓ 42]` — пульс ~1.4 с/кадр, фаза (thinking / имя инструмента / out streaming). Stall warning: >15 с без событий → `⚠️ no data 18s` (подавляется, пока активен инструмент). Очередь — справа от индикатора: `⏳ queued (2): …`.

### Внешние провайдеры (external API)

Проксирование моделей внешних API через `/api/chat` по конфигу `~/.ollama/providers.json`:

```json
{"providers": [{"name": "proxyapi", "base_url": "https://api.proxyapi.ru/v1", "api_key": "sk-...",
  "models": ["deepseek/deepseek-v4.1-flash-1214", "perplexity/sonar", "qwen/qwen4-35b-a3b"],
  "context_window": 131072, "context_windows": {"qwen/qwen4-35b-a3b": 1000000},
  "vision_models": ["anthropic/claude-sonnet-4-5"]}]}
```

- `name` — первый сегмент имени (`proxyapi/deepseek/...`), регистр не важен; `base_url` — OpenAI-совместимая база; `models` — `vendor/model` (видны в `/api/tags` и пикере `/model`); `context_window` — дефолт окна провайдера, `context_windows` — per-model (≤0 отбрасываются); `reasoning_style` — `"aitunnel"` (`{"reasoning":{"effort":"medium"}}`, дефолт) или `"openai"` (`{"reasoning_effort":"medium"}`). Ветка `tryParseExternalModel` в `server/providers.go`.
- **Зрение (vision) у внешних моделей:** провайдеры не сообщают capability, поэтому она задаётся вручную: `"vision": true` (все модели провайдера) или `"vision_models": ["anthropic/claude-sonnet-4-5"]` (точечно). Тогда `Show` возвращает `capabilities: ["tools","vision"]` → агент сам регистрирует `view_image` (+ `screenshot`/`zoom`/`click`/pointer при `xdotool`), а картинки уходят в провайдера как OpenAI content parts — `{"type":"image_url","image_url":{"url":"data:image/png;base64,..."}}` (MIME по сигнатуре, `sniffImageMIME`). Без этих полей — поведение как раньше (только текст).
- **Порядок поиска** (`providerConfigPaths()`): `$OLLAMA_PROVIDERS_CONFIG` — только он (без фолбэков); `$OLLAMA_HOME/providers.json` / `~/.ollama/providers.json`; `/etc/ollama/providers.json` — системный фолбэк. Демон — `User=ollama`, `EnvironmentFile=/etc/ollama/env` (drop-in'ы удалены); путь в `/home/<user>` требует ACL: `sudo setfacl -m u:ollama:x /home/voron`, `u:ollama:rx /home/voron/.ollama`, `u:ollama:r /home/voron/.ollama/providers.json`. Файл держим обычным (не симлинк), `600`/`640`.
- **Per-model system prompts:** `~/.ollama/external_prompts/<provider>/<model_sanitized>.md` (`/` → `_`); нет файла → глобальный `external_system_prompt.md`. Каталоги создаются при первом запуске; стабильный prompt → prompt prefix caching у провайдера.
- **Системный промпт внешних моделей:** только внешние; первый найденный — `$OLLAMA_EXTERNAL_SYSTEM_PROMPT`, затем `external_system_prompt.md` / `system_prompt.md` рядом с `providers.json` (каталог `externalPromptConfigDir()`). Правки подхватываются без рестарта (кэш по mtime + размеру). Попадает как первое `role: system` (не дублируется, если клиент прислал тот же; склеивается с чужим system); в `ShowResponse.System` — TUI показывает в `/system`; `/system off` отключает.
- Внешние модели: TUI по умолчанию поднимает окно до ~10 млн токенов (даже без `context_window`), поэтому история почти не сжимается; точное значение — `context_window`. Автосжатие — `/zip` (по умолчанию вкл.); выкл. — только ручной `/compact`. Порог адаптивный по тирам: <32k → 85%, 32–50k → 90%, 50–80k → 93%, >80k → 95% (`agent/compactor.go`); `OLLAMA_AGENT_COMPACT_AT_TOKENS` — абсолютный потолок (`min(тир × окно, потолок)`), дефолт кода 0 (выкл.).

### Слэш-команды

| Команда | Алиасы | Назначение |
|---|---|---|
| `/model` | — | Переключить модель |
| `/new` | `/новый`, `/нов` | Новый чат |
| `/think` | — | Уровень размышлений (auto/on/off/low/medium/high/max) |
| `/think-forever <level>` | — | Персистентный уровень (low/medium/high/max/off); без аргумента — справка. Сохраняется в `~/.ollama/config.json` |
| `/tools` | — | Вкл/выкл инструменты |
| `/system [on\|off]` | — | Показать / вкл. / выкл. системный промпт |
| `/skills` | — | Скиллы: список, `import codex\|claude\|pi`, `remove <имя>` (горячая перезагрузка) |
| `/mcp [reload]` | — | MCP-серверы: список / переподключение |
| `/compact` | — | Сжать старую часть контекста вручную |
| `/zip [on\|off]` | `/зип` | Автосжатие (по умолчанию вкл.) |
| `/predsave-compaction [on\|off]` | — | Пресейв: JSON-снапшот перед каждой компакцией + непрерывный JSONL-лог `chat-<ts>-dialog.jsonl` (по умолчанию вкл.) |
| `/help` | `/?` | Список команд |
| `/bye` | `/exit` | Выход |
| `/prompt` | `/промт`, `/промпт` | Показать полный промпт, инструменты и сообщения |
| `/очисточередь` | `/clear` | Очистить очередь промптов |
| `/enterwatch [сек]` | `/время` | Автоотправка набранного через N сек бездействия (по умолчанию 120 с; `0` = выкл) |
| `/heartbeat "текст"` | `/авторитм` | Периодически слать сообщение ИИ (по умолчанию до 100 сообщений) |
| `/heartbeat-time <сек>` | `/авторитм-тайм` | Интервал heartbeat (0 = выкл) |
| `/heartbeat-count [кол-во]` | `/авторитм-количество` | Лимит heartbeat (по умолчанию 100; `0` = безлимит) |
| `/token` | `/токен` | Причина остановки и токены под ответами (вкл/выкл) |
| `/fullthink` | `/фуллмысль` | Показать / скрыть полные детали размышлений |
| `/save [файл\|путь]` | `/сохранить-чат` | Сохранить сессию целиком (все блоки + полный запрос в `request`); без аргумента → `~/.ollama/chat-<дата>.json` |
| `/save-clear [файл\|путь]` | — | То же, что `/save`: буквально весь диалог, ничего не обрезается |
| `/add <пути...>` | `/прикрепить` | Текстовые файлы, PDF (`pdftotext`) или папки (верхний уровень) в контекст |

### Spillover (экономия токенов)

Выводы инструментов >~15k символов → файл `$TMPDIR/ollama-spill/{hash}.txt` (`/tmp/ollama-spill/`), в контексте — preview + путь.

### Per-model K/V cache quantization

`PARAMETER kv_cache_type_k q4_1`, `PARAMETER kv_cache_type_v f16`, шорткат `PARAMETER kv_cache_type q8_0` (llama-server `--cache-type-k` / `--cache-type-v`). Приоритет: `kv_cache_type_k/v` → шорткат → глобальная `OLLAMA_KV_CACHE_TYPE` → `f16`; значения `f32, f16, bf16, q8_0, q4_0, q4_1, iq4_nl, q5_0, q5_1`. Невалидный тип — warn и следующий уровень (не роняет загрузку); квантованный V требует flash attention. `ollama list` / `ollama ps` показывают колонки KV-K / KV-V. Резолв — `server/kv_cache.go`, флаги — `llm/server.go`.

### Service (TUI, пункт меню 3)

- **First launch** — пересоздать `~/.ollama` (env, `providers.json` с маскированным `sv-****` ключом, external prompts, knowledge/chats/agent/subagent/hibernate).
- **Recreate env vars (~/.ollama/env)** — полный справочник из реестра `envconfig/registry.go` (все закомментированы). Подтверждение y/n, sudo не нужен.
- **Effective env vars** (подпункт 2) — таблица ВСЕХ глобальных переменных из `envconfig.AsMap()` с effective-значением и победителем `[~/.ollama/env]` / `[process env]` / `[/etc/ollama/env]` / `[default]`; пустые — `<empty>`. Скролл ↑/↓, PgUp/PgDn, назад — esc. Полнота — тест `envconfig/reference_template_test.go`. Подробно — `VORON-RUNBOOK.md §6`.

### Engram/PLE lazy loading (`OLLAMA_ENGRAM_EMBED_LAZY_MODE_ENABLED`)

Для моделей с огромными n-gram таблицами (`per_layer_token_embd`, десятки GB): при `1` добавляется `--lazy-mode on` — таблица остаётся на SSD, строки читаются по требованию. `-ot …=CPU` намеренно не добавляется (ломает `--fit`, llama.cpp#27872). По умолчанию выкл. Bool-граматика (`envconfig.BoolWithDefault`): вкл = `1`/`t`/`true`, выкл = `0`/`f`/`false`/`off`; `on`/`yes` не распознаются → дефолт. Сейчас активна в `~/.ollama/env` (`=1`); в `/etc/ollama/env` — закомментирована. Видна в Service → Effective env vars (GPU / VRAM).

### Обходы багов llama.cpp

- **`"properties": null` в схеме инструмента** — `api.ToolFunctionParameters.Properties` помечено `json:"properties,omitempty"`; инструменты без аргументов (`screenshot`, `windows`) раньше давали `"properties":null` — `llama-b13792` отвергает: `500 JSON schema error at #: properties must be an object`. Теперь ключ отсутствует (`{"type":"object"}`); `"properties":{}` нельзя — это «свойств не разрешено».
- **Проглоченный OOM проектора** — `cudaMalloc failed: out of memory` при аллокации mmproj, но mtmd не падает: `/health` — `ok`, запросы умирают с голым `CUDA error: out of memory`. `llm/llama_server.go` ловит строку в окне `mtmd_backends: using <GPU> backend` → `load_model: loaded multimodal model` и превращает в startup OOM → штатный ретрай `retryWithMMProjCPUOffload` (`--no-mmproj-offload`). Актуально при большом `num_ctx` (200000).

### База знаний (RAG)

`~/.ollama/knowledge/` (`.txt`, `.md`, **`.pdf`** — `pdftotext`). `knowledge_search`: BM25 по чанкам (~500 слов, overlap 10%), SQLite FTS5; чанки несут дату изменения файла, свежие ранжируются выше (`RecencyBoost`/`RecencyHalfLife`, `internal/knowledge`). TUI: «Knowledge base / RAG» → `i` — индексация, `o` — открыть папку.

Короткие клавиши: `Alt+Enter` — перенос строки; `Shift+Tab` — режим доступа; `Ctrl+O` — детали транскрипта; `↑/↓` — предыдущие промпты.
