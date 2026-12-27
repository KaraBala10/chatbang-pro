<div align="center">
  <img src="docs/chatbang-pro-logo.png" alt="" width="112" />
  <h1>chatbang-pro</h1>
  <p><strong>ChatGPT in your terminal, with your own account. No API key.</strong></p>
  <p>
    <a href="https://github.com/KaraBala10/chatbang-pro/releases/latest"><img src="https://img.shields.io/github/v/release/KaraBala10/chatbang-pro?label=release" alt="Latest release" /></a>
    <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-a3e635" alt="MIT license" /></a>
    <img src="https://img.shields.io/badge/platform-Linux%20amd64-111827" alt="Linux amd64" />
  </p>
  <p>
    <a href="#install">Install</a> ·
    <a href="#usage">Usage</a> ·
    <a href="#scripts">Scripts</a> ·
    <a href="#ai-agents">AI agents</a> ·
    <a href="#settings">Settings</a> ·
    <a href="#troubleshooting">Troubleshooting</a> ·
    <a href="CHANGELOG.md">Changelog</a>
  </p>
  <img src="docs/demo.gif" alt="A question asked with chatbang-pro -m; the answer, with a table and a Go example, is typed out in the terminal" width="720" />
</div>

chatbang-pro runs the ChatGPT website in a local browser that you do not see, and brings the conversation to your terminal.

- **Live, formatted replies** with tables and colored code, typed out as ChatGPT writes them
- **Files and images** in both directions: attach your own, and get generated ones saved to disk
- **Made for pipes**: feed it logs or code, and read back plain markdown
- **Your ChatGPT, as it is**: custom GPTs, temporary chats, and image generation, in any interface language

## Install

You need Linux on amd64, a ChatGPT account, and a Chromium-based browser (Chromium, Chrome, Edge, Brave, Vivaldi, …).

**1. Get a browser**, if you have none of these:

| System | Command |
| --- | --- |
| Ubuntu | `sudo snap install chromium` |
| Debian | `sudo apt install chromium` |
| Fedora | `sudo dnf install chromium` |
| Arch | `sudo pacman -S chromium` |

**2. Get chatbang-pro:**

```bash
mkdir -p ~/.local/bin
curl -fL https://github.com/KaraBala10/chatbang-pro/releases/latest/download/chatbang-pro.tar.gz | tar -xz -C ~/.local/bin
```

If the command is not found afterwards, add `~/.local/bin` to your `PATH`.

**3. Log in once:**

```bash
chatbang-pro --config
```

Pick a browser where you are already logged in to ChatGPT to copy that login, or log in by hand in the window that opens. It continues by itself as soon as you are logged in.

To update, repeat step 2.

## Usage

### Chat

```bash
chatbang-pro
```

Type at the `>` prompt; follow-up questions stay in the same conversation. **Ctrl+C** stops a reply and keeps what was written so far. `exit` leaves.

| Key | What it does |
| --- | --- |
| ↑ ↓ | Earlier questions; inside a longer question, move between its lines |
| ← →, Ctrl+← →, Home, End | Move by character, by word, to the start or end |
| Alt+Enter, Ctrl+J, or `\` before Enter | Start a new line |
| Ctrl+W, Ctrl+U, Ctrl+K | Delete the word before the cursor, or up to the start or end of the line |
| Ctrl+C | Clear the question |
| Ctrl+D | Leave, when the line is empty |

Pasted text stays one question, however many lines it has.

Attach a file by writing `@` before its path:

```text
> summarize @notes.txt
> what is in @"my photo.png"?
```

### One question

```bash
chatbang-pro -m "What is 2+2?"
chatbang-pro -m "What is in this picture?" -f photo.png
chatbang-pro -m "Compare these two" -f old.csv -f new.csv
cat error.log | chatbang-pro -m "What is wrong here?"
```

Each `-m` question starts a new chat. The first one also starts the browser, which then stays open in the background so that the next ones are faster. It closes after 10 minutes without use, or right away with `chatbang-pro --stop`.

### Images and files from ChatGPT

```bash
chatbang-pro -m "Generate an image of a lighthouse at night"
chatbang-pro -m "Make this logo blue" -f logo.png
```

Pictures are saved in `~/chatbang/images`, and files that ChatGPT creates in `~/chatbang/files`. The reply shows where.

### Custom GPTs and temporary chats

```bash
chatbang-pro -g https://chatgpt.com/g/g-xxxx
chatbang-pro --temp
```

`-g` also takes a `g-…` id. The two can be combined.

### All options

| Option | What it does |
| --- | --- |
| `-m`, `--message` | Ask one question, print the reply, and exit |
| `-f`, `--file` | Attach a file or image to the `-m` question; repeat for more |
| `-g`, `--gpt` | Chat with a custom GPT |
| `--temp` | Use a temporary chat, which is not saved to your history |
| `--config` | Set up or renew the login |
| `--doctor` | Check that everything works, and say what to fix if not |
| `--stop` | Close the background browser |
| `--instances` | Show how many chatbang-pro sessions are running |
| `--no-headless` | Show the browser window |
| `--headless` | Hide it, if the settings say otherwise |
| `-h`, `--help` | Show help |

## Scripts

The reply goes to stdout between two marker lines. Everything else, such as `[Thinking...]` and the link to the conversation, goes to stderr.

```text
<<<chatbang-pro
Here is your picture.
[image] /home/you/chatbang/images/20261224-153455-e640168b.png
>>>
```

When stdout is not a terminal, the reply is plain markdown and arrives in one piece. To get only the text:

```bash
chatbang-pro -m "Write a haiku about rivers" 2>/dev/null | sed '1d;$d'
```

- The exit status is 0 on success, 1 when something failed, and 2 for wrong options.
- Saved files are listed as `[image] path` and `[file] path`.
- `-m` reads piped input. In a loop such as `while read`, add `< /dev/null` so that it does not consume the lines.
- Piped text over 30,000 bytes is attached as a file, which counts toward ChatGPT's upload limit.
- Commands can run at the same time; each one beyond the first starts a browser of its own, up to nine in total.

## AI agents

[`skills/chatbang-pro/SKILL.md`](skills/chatbang-pro/SKILL.md) teaches Claude Code, and other agents that read `SKILL.md` files, to use chatbang-pro: how to ask, attach files, and read the answer, and when to check with you before sending something. For Claude Code:

```bash
mkdir -p ~/.claude/skills/chatbang-pro
curl -fL https://raw.githubusercontent.com/KaraBala10/chatbang-pro/main/skills/chatbang-pro/SKILL.md -o ~/.claude/skills/chatbang-pro/SKILL.md
```

Then ask for it in your own words, such as "get a second opinion from ChatGPT on this function", or type `/chatbang-pro`.

## Settings

Optional, in `~/.config/chatbang/chatbang`:

```ini
browser=/usr/bin/chromium-browser
headless=true
keepalive=10m
```

| Setting | Meaning |
| --- | --- |
| `browser` | Which browser to use. Found automatically when missing |
| `headless` | `false` shows the browser window |
| `keepalive` | How long the browser stays open after a `-m` question, such as `30m`. `off` closes it every time |
| `history` | `off` stops keeping your questions for the ↑ key in `~/.config/chatbang/history`. Questions from temporary chats are never saved |
| `profile` | Where the browser keeps your login: `~/.config/chatbang/profile_data`, or `~/chatbang/profile_data` with Snap Chromium, which cannot use hidden directories |

The profile directory holds your ChatGPT login. Keep it private.

## Troubleshooting

```bash
chatbang-pro --doctor
```

It checks the browser, the login, and ChatGPT's page, sends one short message in a temporary chat, and tells you how to fix what is broken.

| Problem | What to do |
| --- | --- |
| "ChatGPT is not logged in" | Run `chatbang-pro --config` |
| ChatGPT asks to confirm you are human | Run `chatbang-pro --no-headless` and confirm it in the window |
| It worked before and now nothing is found on the page | ChatGPT may have changed its page. Update chatbang-pro, and look for a fix in the [latest release](https://github.com/KaraBala10/chatbang-pro/releases/latest) |

## Good to know

- This is an unofficial tool that automates chatgpt.com. It is not made or supported by OpenAI, which can change or block it at any time. Check that your use fits [OpenAI's terms](https://openai.com/policies/).
- The limits of your ChatGPT plan apply, including those for uploads and images.
- Questions and attachments go to ChatGPT, as they do on the website.

## Build from source

Requires [Go 1.26+](https://go.dev/dl/).

```bash
git clone https://github.com/KaraBala10/chatbang-pro.git
cd chatbang-pro
./build.sh
```

This installs to `~/.local/bin`. Use `SKIP_INSTALL=1 ./build.sh` to only build.

## License

[MIT](LICENSE) © 2025 Ahmed Hossam, 2026 [KaraBala](https://github.com/KaraBala10). Based on [chatbang](https://github.com/ahmedhosssam/chatbang).
