<p align="center">
  <img src=".github/assets/text.png" width="512" alt="JustRay">
</p>

<p align="center">
  <a href="https://github.com/luynrs/justray/commits/main"><img alt="Last commit" src="https://img.shields.io/github/last-commit/luynrs/justray?style=for-the-badge&logo=github&logoColor=white&labelColor=1e1e2e&color=cba6f7"></a>
  <img alt="Platforms" src="https://img.shields.io/badge/platform-linux%20%7C%20macOS%20%7C%20windows-cba6f7?style=for-the-badge&logo=linux&logoColor=white&labelColor=1e1e2e">
  <a href="https://github.com/luynrs/justray/releases"><img alt="Version" src="https://img.shields.io/github/v/release/luynrs/justray?style=for-the-badge&logo=git&logoColor=white&labelColor=1e1e2e&color=cba6f7"></a>
</p>

<p align="center">
  A modern VPN client that lives in your terminal
</p>

<p align="center">
  <a href="README.md">English</a> / <a href=".github/docs/README.RU.md">Русский</a> / <a href=".github/docs/README.CN.md">简体中文</a>
</p>

<p align="center">
  <img src=".github/assets/tui.gif" width="100%" alt="JustRay TUI">
</p>

### Features

- **Modern protocols:** VMess, VLESS (including XHTTP), Trojan, WireGuard/AmneziaWG, Shadowsocks, Hysteria 1/2, TUIC, AnyTLS, SOCKS5 and others
- **Flexible:** import subscriptions from raw links or Clash/Mihomo YAML, sing-box or Xray JSON with automatic refresh and a wide range of settings
- **Headless:** the daemon and embedded sing-box core run independently from the TUI, keeping connections alive after you detach
- **Lightweight:** 50 MB binary using about 50 MB of RAM
- **Rule-based routing:** rules for apps, domains, wildcard patterns and GeoIP/GeoSite
- **Cross-platform:** runs in modern terminals on Linux, macOS 13+, and Windows 1803+

### Installation

Using package manager:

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

Alternatively, with [x-cmd](https://www.x-cmd.com/mod/eget):

```bash
x eget use luynrs/justray
```

Or via script:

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

### Usage

Run `justray`, press `a` to add a subscription or node, then select a node and hit `Enter`. Press `q` to leave the TUI.

If you install JustRay via a package manager (except winget) or a script, you can also use the short alias `jray` for `justray`.

#### Source IP routing

Press `o`, open Routing and add `src:192.168.230.2/32` under Proxy to
send connections from that client to the selected node. Use `direct all`
for unmatched traffic. Direct and Block also accept `src:` rules.
Plain IPs and networks still match destinations. IPv6 is supported.

Forwarded traffic must reach the tunnel with the original source address.
Configure forwarding and a firewall separately on the gateway. The rule
alone cannot prevent traffic from bypassing a stopped tunnel.

#### Connection

- `justray up [<node> | --regex <node>] [--tun | --proxy]`: start the daemon and connect
- `justray down`: disconnect
- `justray stop`: stop the daemon
- `justray probe [sub | id | name]`: probe node latencies
- `justray status [--json]`: show connection status
- `justray logs [daemon | engine] [-f]`: view logs

#### Subscriptions & Nodes

`justray subscription <command>` or `justray sub <command>`

- `add <url>`: add a subscription or raw protocol link
- `remove <id | name>`: remove a subscription by ID or name
- `refresh [id | name]`: refresh subscriptions
- `list [--json]`: list subscriptions and nodes

#### Additional

- `-h`, `--help`: show help
- `-v`, `--version`: show the current version

### Keybinds

| **Key**      | **Action**              | **Key**       | **Action**             |
| ------------ | ----------------------- | ------------- | ----------------------- |
| `↑/↓`, `k/j`   | Navigate                    | `Shift+↑/↓`   | Reorder subscriptions  |
| `←/→`, `h/l`   | Fold / expand               | `Enter`       | Toggle / connect       |
| `Home` / `End` | Jump to top / bottom        | `/`           | Filter nodes           |
| `t` / `T`      | Ping selected / all         | `r` / `R`     | Refresh selected / all |
| `m`            | Switch mode (PROXY / TUN)   | `?`           | Show help              |
| `a`            | Add subscription / node     | `d`           | Delete subscription    |
| `o`            | Open settings               | `Tab`         | Switch settings tabs   |
| `Esc`          | Save settings / cancel edit | `q`, `Ctrl+C` | Exit TUI               |

### Screenshots

| Main UI | Add modal |
|:---:|:---:|
| ![JustRay](.github/assets/screenshots/main.png) | ![JustRay (Add)](.github/assets/screenshots/add.png) |
| **TTY** | **Settings** |
| ![JustRay (TTY)](.github/assets/screenshots/tty.png) | ![JustRay (Settings)](.github/assets/screenshots/settings.png) |

### License
[GPL-3.0](LICENSE)
