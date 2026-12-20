set -eu
case "$name" in
    claude)
        export DISABLE_AUTOUPDATER=1
        if [[ -n ${CONTINUUM_SESSION:-} && -f $HOME/.claude/settings.json ]]; then
            set -- --settings "$HOME/.claude/settings.json" "$@"
        fi
        ;;
    pi)
        export PI_SKIP_VERSION_CHECK=1 PI_TELEMETRY=0
        if [[ -n ${CONTINUUM_SESSION:-} ]]; then
            set -- -e "$CONTINUUM_HOOKS/pi/continuum-paths.ts" \
                   -e "$CONTINUUM_HOOKS/pi/continuum-hooks.ts" "$@"
        fi
        ;;
    agy)
        export AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1 AGY_CLI_DISABLE_AUTO_UPDATE=1
        ;;
    vibe)
        export VIBE_HOME="$HOME/.vibe"
        ;;
esac
exec "$program" "$@"
