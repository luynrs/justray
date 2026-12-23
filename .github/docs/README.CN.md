<p align="center">
  <img src="../assets/text.png" width="512" alt="JustRay">
</p>

<p align="center">
  <a href="https://github.com/luynrs/justray/commits/main"><img alt="最近提交" src="https://img.shields.io/github/last-commit/luynrs/justray?style=for-the-badge&logo=github&logoColor=white&labelColor=1e1e2e&color=cba6f7"></a>
  <img alt="支持的平台" src="https://img.shields.io/badge/platform-linux%20%7C%20macOS%20%7C%20windows-cba6f7?style=for-the-badge&logo=linux&logoColor=white&labelColor=1e1e2e">
  <a href="https://github.com/luynrs/justray/releases"><img alt="版本" src="https://img.shields.io/github/v/release/luynrs/justray?style=for-the-badge&logo=git&logoColor=white&labelColor=1e1e2e&color=cba6f7"></a>
</p>

<p align="center">
  住在终端里的 VPN 客户端
</p>

<p align="center">
  <a href="../../README.md">English</a> / <a href="README.RU.md">Русский</a> / <a href="README.CN.md">简体中文</a>
</p>

<p align="center">
  <img src="../assets/tui.gif" width="100%" alt="JustRay TUI">
</p>

### 功能

- **协议支持：** VMess、VLESS（含 XHTTP）、Trojan、WireGuard/AmneziaWG、Shadowsocks、Hysteria 1/2、TUIC、AnyTLS、SOCKS5 等
- **导入与设置：** 可导入节点链接，以及 Clash/Mihomo YAML、sing-box 或 Xray JSON 格式的订阅，支持自动更新和多种设置
- **后台运行：** 后台服务和内嵌的 sing-box 核心独立于 TUI 运行，关闭界面后仍保持连接
- **轻量：** 二进制文件 50 MB，内存占用约 50 MB
- **基于规则的路由：** 支持应用、域名、通配符和 GeoIP/GeoSite 规则
- **平台支持：** 可在 Linux、macOS 13+ 和 Windows 1803+ 的现代终端中运行

### 安装

使用包管理器：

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

也可以使用 [x-cmd](https://www.x-cmd.com/mod/eget)：

```bash
x eget use luynrs/justray
```

或通过脚本安装：

```bash
# Linux / macOS
curl -fsSL https://raw.githubusercontent.com/luynrs/justray/main/install.sh | sh
```

```powershell
# Windows
irm https://raw.githubusercontent.com/luynrs/justray/main/install.ps1 | iex
```

Nix：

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

### 使用

运行 `justray`，按 `a` 添加订阅或节点，然后选中节点并按 `Enter` 连接。按 `q` 退出 TUI。

通过包管理器（winget 除外）或脚本安装后，也可以用 `jray` 代替 `justray`。

#### 连接

- `justray up [<node> | --regex <node>] [--tun | --proxy]`：启动后台服务并连接
- `justray down`：断开连接
- `justray stop`：停止后台服务
- `justray probe [id | name | --regex <pattern>]`：测量单个节点、指定订阅下的节点或全部节点的延迟
- `justray status [--json]`：查看连接状态
- `justray logs [daemon | engine] [-f]`：查看日志

#### 订阅与节点

`justray subscription <command>` 或 `justray sub <command>`

- `add <url>`：添加订阅或节点链接
- `remove <id | name>`：删除订阅或手动添加的节点
- `refresh [id | name]`：更新订阅
- `list [--json]`：列出订阅和节点

#### 其他选项

- `-h`、`--help`：显示帮助
- `-v`、`--version`：显示当前版本

### 快捷键

| **按键** | **操作** | **按键** | **操作** |
| ------------ | ------------ | ------------ | ------------ |
| `↑/↓`、`k/j`   | 移动光标                   | `Shift+↑/↓`   | 调整订阅顺序           |
| `←/→`、`h/l`   | 折叠 / 展开                | `Enter`       | 连接 / 断开连接        |
| `Home` / `End` | 跳转到顶部 / 底部          | `/`           | 筛选节点               |
| `t` / `T`      | 测量选中节点 / 所有节点的延迟 | `r` / `R`     | 更新选中订阅 / 所有订阅 |
| `m`            | 切换模式（PROXY / TUN）    | `?`           | 显示帮助               |
| `a`            | 添加订阅 / 节点            | `d`           | 删除订阅               |
| `o`            | 打开设置                   | `Tab`         | 切换设置标签页         |
| `Esc`          | 保存设置 / 取消编辑        | 设置中的 `q`   | 取消更改               |
| 节点列表中的 `q` | 退出 TUI                  | `Ctrl+C`      | 从任意界面退出 TUI     |

### 截图

| 主界面 | 添加弹窗 |
|:---:|:---:|
| ![JustRay](../assets/screenshots/main.png) | ![JustRay (Add)](../assets/screenshots/add.png) |
| **TTY** | **设置** |
| ![JustRay (TTY)](../assets/screenshots/tty.png) | ![JustRay (Settings)](../assets/screenshots/settings.png) |

### 许可证

[GPL-3.0](../../LICENSE)
