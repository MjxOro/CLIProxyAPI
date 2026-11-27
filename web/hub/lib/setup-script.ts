// Same output as the old hub page: writes the hub into Claude Code's settings.json (keeping a backup) and,
// when Codex is installed and has no provider chosen yet, adds a cliproxy provider to it.
export function setupScript(base: string, token: string): string {
  return [
    "python3 - <<'PY'",
    "import json, os, pathlib, re, shutil",
    `base, token = ${JSON.stringify(base)}, ${JSON.stringify(token)}`,
    "home = pathlib.Path.home()",
    "claude = pathlib.Path(os.environ.get('CLAUDE_CONFIG_DIR') or home / '.claude')",
    "claude.mkdir(parents=True, exist_ok=True)",
    "settings = claude / 'settings.json'",
    "data = json.loads(settings.read_text() or '{}') if settings.exists() else {}",
    "if settings.exists(): shutil.copy(settings, str(settings) + '.bak-cliproxy')",
    "data.setdefault('env', {}).update({'ANTHROPIC_BASE_URL': base, 'ANTHROPIC_AUTH_TOKEN': token})",
    "settings.write_text(json.dumps(data, indent=2) + '\\n')",
    "print('Claude Code ->', base, '(' + str(settings) + ')')",
    "codex = pathlib.Path(os.environ.get('CODEX_HOME') or home / '.codex')",
    "conf = codex / 'config.toml'",
    "text = conf.read_text() if conf.exists() else ''",
    "if not (shutil.which('codex') or codex.exists()):",
    "    print('Codex not installed: skipped')",
    "elif re.search(r'^\\s*model_provider\\s*=', text, re.M) or '[model_providers.cliproxy]' in text:",
    "    print('Codex already has a model_provider in', conf, '- left unchanged')",
    "else:",
    "    codex.mkdir(parents=True, exist_ok=True)",
    "    if conf.exists(): shutil.copy(conf, str(conf) + '.bak-cliproxy')",
    "    block = ('\\n[model_providers.cliproxy]\\nname = \"CLIProxyAPI\"\\nbase_url = \"' + base + '/v1\"\\nwire_api = \"responses\"\\n'",
    "             'requires_openai_auth = false\\nsupports_websockets = true\\nexperimental_bearer_token = \"' + token + '\"\\n')",
    "    conf.write_text('model_provider = \"cliproxy\"\\n' + text + block)",
    "    print('Codex ->', base + '/v1', '(' + str(conf) + ')')",
    "PY",
  ].join("\n");
}

export function envBlock(base: string, token: string): string {
  return [
    `export ANTHROPIC_BASE_URL=${base}`,
    `export ANTHROPIC_AUTH_TOKEN=${token}`,
    `export OPENAI_BASE_URL=${base}/v1`,
    `export OPENAI_API_KEY=${token}`,
  ].join("\n");
}
