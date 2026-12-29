# uv lock without building. Where only the project's own build says its version or what it
# needs, uv cannot lock, and the fetch goes by the uv.lock there is. Any other failure is
# the fetch's.
out=$(NO_COLOR=1 uv lock --no-build 2>&1)
code=$?
printf '%s\n' "$out"
[ "$code" -eq 0 ] && exit 0
case $out in
*'Failed to build `'*' @ file://'*'is disabled'*) ;;
*' @ editable+'*' marked as `--no-build` '*) ;;
*' @ virtual+'*' marked as `--no-build` '*) ;;
*) exit "$code" ;;
esac
[ -f uv.lock ] || exit "$code"
echo 'uv cannot lock this project without building it: the fetch goes by the uv.lock there is'
