<p align="center">
  <img src="../assets/text.png" width="512" alt="JustRay">
</p>

<p align="center">
  <a href="https://github.com/luynrs/justray/commits/main"><img alt="Последний коммит" src="https://img.shields.io/github/last-commit/luynrs/justray?style=for-the-badge&logo=github&logoColor=white&labelColor=1e1e2e&color=cba6f7"></a>
  <img alt="Платформы" src="https://img.shields.io/badge/platform-linux%20%7C%20macOS%20%7C%20windows-cba6f7?style=for-the-badge&logo=linux&logoColor=white&labelColor=1e1e2e">
  <a href="https://github.com/luynrs/justray/releases"><img alt="Версия" src="https://img.shields.io/github/v/release/luynrs/justray?style=for-the-badge&logo=git&logoColor=white&labelColor=1e1e2e&color=cba6f7"></a>
</p>

<p align="center">
  Современный VPN-клиент, обитающий в вашем терминале
</p>

<p align="center">
  <a href="../../README.md">English</a> / <a href="README.RU.md">Русский</a> / <a href="README.CN.md">简体中文</a>
</p>

<p align="center">
  <img src="../assets/tui.gif" width="100%" alt="JustRay TUI">
</p>

### Возможности

- **Протоколы:** VMess, VLESS (включая XHTTP), Trojan, WireGuard/AmneziaWG, Shadowsocks, Hysteria 1/2, TUIC, AnyTLS, SOCKS5 и другие
- **Гибкий:** импорт подписок из ссылок, Clash/Mihomo YAML, sing-box или Xray JSON с автоматическим обновлением и широким выбором настроек
- **Автономный:** демон и встроенное ядро sing-box работают независимо от TUI, сохраняя подключение после закрытия интерфейса
- **Легковесный:** бинарь на 50 МБ, около 50 МБ RAM
- **Маршрутизация:** правила для приложений, доменов, wildcard-шаблонов и GeoIP/GeoSite
- **Кроссплатформенный:** работает в современных терминалах на Linux, macOS 13+ и Windows 1803+

### Установка

Через пакетный менеджер:

```bash
# macOS
brew install luynrs/tap/justray
```

```bash
# Arch Linux
yay -S justray-bin
```

```powershell
# Windows
winget install luynrs.justray
```

С использованием [x-cmd](https://www.x-cmd.com/mod/eget):

```bash
x eget use luynrs/justray
```

Или через скрипт:

```bash
# Linux / macOS
curl -fsSL https://raw.githubusercontent.com/luynrs/justray/main/install.sh | sh
```

```powershell
# Windows
irm https://raw.githubusercontent.com/luynrs/justray/main/install.ps1 | iex
```

Nix:

```bash
nix run github:luynrs/justray
```

```nix
# NixOS
# justray.url = "github:luynrs/justray"
{
  imports = [ inputs.justray.nixosModules.default ];
  programs.justray.enable = true;
}
```

```nix
# Home Manager
{
  imports = [ inputs.justray.homeManagerModules.default ];
  services.justray.enable = true;
}
```

### Использование

Запустите `justray`, нажмите `a`, чтобы добавить подписку или ноду, затем выберите ноду и нажмите `Enter`. Нажмите `q`, чтобы выйти из TUI.

При установке через пакетный менеджер (кроме winget) или скрипт также доступен короткий алиас `jray` для `justray`.

#### Подключение

- `justray up [<node> | --regex <node>] [--tun | --proxy]`: запустить демон и подключиться
- `justray down`: отключиться
- `justray stop`: остановить демон
- `justray probe [id | name | --regex <pattern>]`: измерить пинг одной ноды, подписки или всех нод
- `justray status [--json]`: показать состояние подключения
- `justray logs [daemon | engine] [-f]`: просмотреть логи

#### Подписки и ноды

`justray subscription <command>` или `justray sub <command>`

- `add <url>`: добавить подписку или ссылку на ноду
- `remove <id | name>`: удалить подписку или добавленную вручную ноду
- `refresh [id | name]`: обновить подписки
- `list [--json]`: вывести список подписок и нод

#### Дополнительно

- `-h`, `--help`: показать справку
- `-v`, `--version`: показать текущую версию

### Горячие клавиши

| **Кнопка** | **Действие** | **Кнопка** | **Действие** |
| ------------ | ------------ | ------------ | ------------ |
| `↑/↓`, `k/j`   | Навигация                  | `Shift+↑/↓`   | Изменить порядок подписок |
| `←/→`, `h/l`   | Свернуть / развернуть      | `Enter`       | Подключиться / отключиться |
| `Home` / `End` | В начало / конец списка    | `/`           | Фильтровать ноды       |
| `t` / `T`      | Проверить задержку выбранной / всех нод | `r` / `R` | Обновить выбранную / все подписки |
| `m`            | Переключить режим (PROXY / TUN) | `?`      | Показать справку       |
| `a`            | Добавить подписку / ноду   | `d`           | Удалить подписку       |
| `o`            | Открыть настройки          | `Tab`         | Переключить вкладку настроек |
| `Esc`          | Сохранить настройки / отменить ввод | `q` в настройках | Отменить изменения |
| `q` в списке нод | Выйти из TUI             | `Ctrl+C`       | Выйти из TUI с любого экрана |

### Скриншоты

| Основной интерфейс | Окно добавления |
|:---:|:---:|
| ![JustRay](../assets/screenshots/main.png) | ![JustRay (Add)](../assets/screenshots/add.png) |
| **TTY** | **Настройки** |
| ![JustRay (TTY)](../assets/screenshots/tty.png) | ![JustRay (Settings)](../assets/screenshots/settings.png) |

### Лицензия

[GPL-3.0](../../LICENSE)
