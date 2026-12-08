# Guide: agents

any-rag teaches coding agents how to use it in two ways: an embedded skill that you install as a `SKILL.md` file, and the same text served as MCP server instructions. Both are rendered from the same enabled skills, so they never disagree.

## Show and install skills

`any-rag skills show` prints the rendered enabled skills (name them to print only those). The built-in skill is `any-rag`: when to search, how to store and link documents, and how to use meta.

```sh ci
mkdir -p "$PWD/.any-rag-guide" && cd "$PWD/.any-rag-guide"
shown=$(any-rag skills show any-rag)
grep -q "any-rag" <<<"$shown"
any-rag skills install
test -f .claude/skills/any-rag/SKILL.md
any-rag skills install --dir ./agent-skills any-rag
test -f agent-skills/any-rag/SKILL.md
```

`skills install` writes `<dir>/<name>/SKILL.md`. The default dir is `.claude/skills` under the current directory, `--user` uses `~/.claude/skills`, and `--dir` picks any directory (`--dir` and `--user` are mutually exclusive). A `SKILL.md` that install wrote earlier is overwritten (so re-running updates it); any other file is left unchanged and reported.

## Overrides and disabling

Skills are configured under `skills.items` and merge by name across config layers, like collections:

```yaml
skills:
  items:
    - name: any-rag            # same name as the built-in: replaces its body
      description: Use the team knowledge base before answering.
      file: skills/any-rag.md  # relative to the config file that declares it
    - name: runbooks           # a new skill
      description: Look up runbooks before operating production.
      content: |
        Search the `runbooks` collection first and cite the path.
```

A body is a Go template with `.Fields` and `.FieldsText` (the field definitions below), set either inline as `content` or as `file`. `enabled: false` on an item in any layer disables it, including the built-in; a bare `{name: any-rag, enabled: true}` in a later layer re-enables it.

## MCP instructions

`any-rag mcp` and `any-rag serve` send the enabled skills as the MCP server instructions, so a client that supports them learns the workflow without any file installed. Set `skills.instructions: false` (`ANY_RAG_SKILLS__INSTRUCTIONS=false`) to turn that off and rely on installed files only.

## Field definitions in the skill

When `meta.fields` defines `internal_meta` keys, the rendered skill lists them (name, description, pattern, required) and the MCP `ingest` and `set_meta` tool descriptions carry the same list, so an agent sets only keys that will be accepted. Without definitions the skill says any valid key is accepted. See [concepts](../concepts.md) for the enforcement rules.
