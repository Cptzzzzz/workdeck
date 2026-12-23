# 通过 Workdeck 使用 SSH

Workdeck CLI 通过 Hub 和节点 Agent 建立 SSH 连接。节点不需要公网地址、入站 SSH 端口或独立的 sshd。节点上的命令和 SFTP 使用 Agent 的系统账户及其权限。 每个 SSH 连接直接启动命令或交互 shell，不创建 Workdeck 工作台终端，也不在会话列表中留下条目。

## 启用节点

升级 Hub 和 Agent 后，在需要连接的节点上为 Workdeck Agent 设置 `WORKDECK_SSH=1`。例如使用 systemd drop-in，普通用户服务运行 `systemctl --user edit workdeck-agent`，root 服务运行 `sudo systemctl edit workdeck-agent`，填写：

```ini
[Service]
Environment=WORKDECK_SSH=1
```

保存后分别用 `systemctl --user restart workdeck-agent` 或 `sudo systemctl restart workdeck-agent` 重启对应 Agent。关闭 SSH 功能时删除该 drop-in 并重启 Agent。现有网页终端与该功能各自运行。

## 安装与登录

从 Hub 的 `/downloads/` 下载对应平台的 `workdeck-cli`，将其重命名为 `workdeck-cli`（Windows 使用 `workdeck-cli.exe`）并放到本机 PATH 中。支持 Windows、Linux 和 macOS 的 amd64、arm64。安装 OpenSSH 后在交互终端执行：

```sh
workdeck-cli login https://workdeck.example.com
workdeck-cli nodes
workdeck-cli config
```

登录时输入 Workdeck 用户名和密码。CLI 使用本次登录创建独立的 30 天 SSH 客户端凭据，随后退出临时登录。默认授权这个客户端访问全部已启用 SSH 的节点。如果只授权一个节点，登录时在 Hub 地址后加上节点 ID。

`config` 输出生成的 SSH 配置文件路径。以 `node-a` 为例，在 Linux 或 macOS 上使用：

```sh
ssh -F "$(workdeck-cli config)" wd-node-a 'hostname; pwd'
scp -F "$(workdeck-cli config)" ./file.txt wd-node-a:~/file.txt
```

Windows PowerShell 中可先执行 `$config = workdeck-cli config`，再执行 `ssh -F $config wd-node-a`。重名或不符合 SSH 主机名规则的节点可以使用 `wd-<节点ID>`。节点列表或名称变化后重新运行 `config`。

CLI 从已认证的 Hub 取得节点登记公钥，为 OpenSSH 生成独立的 known_hosts，并启用主机密钥校验。Hub 仅转发 SSH 字节流。SSH 服务不再要求第二份节点登录凭据，信任由 Workdeck 客户端授权和节点身份提供。客户端凭据在 Linux 和 macOS 存放于用户配置目录并限制为用户可读，在 Windows 使用当前用户的 DPAPI 加密。

## 管理工作台终端

CLI 也可列出和删除客户端授权节点上的工作台终端：

```sh
workdeck-cli terminals
workdeck-cli terminal-delete <终端ID> --yes
```

删除会结束该工作台终端及其运行中的进程，并清除未保存的工作区草稿。客户端凭据可管理其授权节点上的终端，包括 Codex 终端，请妥善保管凭据。

## 撤销与限制

在客户端运行 `workdeck-cli logout` 会撤销自身凭据。在网页设置的 SSH 客户端列表中也可以撤销设备，撤销会立即中断该设备的连接。节点撤销或 Agent 断线会关闭对应连接。客户端凭据过期后需重新登录。

Hub 只在日志中记录客户端 ID、节点 ID、连接 ID 和连接的开始与结束，不记录命令或文件内容。更改 Workdeck 管理员密码会撤销所有 SSH 客户端凭据并断开已有 SSH 连接。

每个 SSH 连接在节点 Agent 的运行账户下执行。交互终端、执行命令、SFTP 和现代 OpenSSH 的 scp 可用。端口转发、代理转发、指定其他系统用户、SSH 证书登录和 SSH 连接断线恢复暂不支持。中断后不会自动重放命令；需要跨断线持续运行的任务请使用 tmux、systemd 或已有 Workdeck 持久终端。
