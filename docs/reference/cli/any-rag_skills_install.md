## any-rag skills install

Write the skills as <dir>/<name>/SKILL.md (default .claude/skills in the current directory)

### Synopsis

Write each enabled skill (or the named ones) to <dir>/<name>/SKILL.md. The default dir is .claude/skills under the current directory; --user uses ~/.claude/skills; --dir picks any directory, for other harnesses.

A SKILL.md that install wrote earlier is overwritten; any other file is left unchanged and reported.

```
any-rag skills install [name...] [flags]
```

### Options

```
      --dir string   directory that receives <name>/SKILL.md
  -h, --help         help for install
      --user         install into ~/.claude/skills
```

### Options inherited from parent commands

```
      --config string         path to a config file layered over the discovered ones (default: $ANY_RAG_CONFIG); discovery: user config dir, then .any-rag/ from $HOME down to the working directory, then $ANY_RAG_DIR
      --database-url string   database URL
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
  -o, --output string         output format: text or json (default "text")
      --tenant string         local tenant: the tenant of the local principal and, with sqlite, its own database file (ANY_RAG_TENANT wins over this flag)
```

### SEE ALSO

* [any-rag skills](any-rag_skills.md)	 - Show and install the agent skills

