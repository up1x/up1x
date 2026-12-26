# Agent markers

A CLI client that finds one of these environment variables in its own
environment sends its name to the kernel, and the caller becomes
`agent:<user>` with the surface `cli`. A marker only ever lowers what a
caller may do; it is not a security boundary.

| Variable | Counts when | Set by |
| --- | --- | --- |
| `UP1X_AGENT` | `1` | anyone who runs an agent and wants up1x to know, and up1x itself for the programs it runs for one ([`plugins.md`](plugins.md#programs-of-an-agent)) |
| `AI_AGENT` | not empty | tools that follow the generic convention |
| `CLAUDECODE` | `1` | Claude Code, for the commands it runs |
| `GEMINI_CLI` | `1` | Gemini CLI, for the commands its shell tool runs |
| `CURSOR_AGENT` | `1` | Cursor, for the commands its agent runs |

Each entry is a whole variable name, never a prefix. Variables that a user
sets to configure a tool, such as `CODEX_HOME`, are never markers: a marker
that a user sets in their own shell would mark their own terminal as an
agent, and they could no longer approve anything from it.

A tool enters this list only once its own documentation names the variable
it sets for the commands it runs. For a tool that sets none, set
`UP1X_AGENT=1` in its own configuration. For Codex, in `config.toml`:

```toml
[shell_environment_policy]
set = { UP1X_AGENT = "1" }
```
