# go mod download in each module below this one, but where go itself does not look. One
# that cannot be downloaded is told and fails no fetch.
find . -maxdepth 12 '(' -name vendor -o -name testdata -o -name '.?*' -o -name '_*' ')' -prune \
	-o -type f -name go.mod ! -path ./go.mod -print | (
	n=0
	while IFS= read -r mod; do
		n=$((n + 1))
		if [ "$n" -gt 64 ]; then
			echo 'there are more than 64 modules below this one: the rest are not downloaded'
			break
		fi
		(cd "$(dirname "$mod")" && go mod download) || printf '%s: not downloaded\n' "$mod"
	done
)
exit 0
