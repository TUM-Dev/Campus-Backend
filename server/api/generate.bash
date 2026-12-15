#!/bin/bash

# needs buf: https://docs.buf.build/installation#github-releases
BASEDIR=$(dirname "$0")
echo making sure that this script is run from $BASEDIR
pushd $BASEDIR > /dev/null

echo updating the generated files
export PATH="$PATH:$(go env GOPATH)/bin"
buf dep update || exit 1
buf generate || exit 1

# grpc-gateway infers a default from the first enum member. For feeds,
# omission means all editions. omit_enum_default_value would also hide German.
python3 - <<'PYTHON' || exit 1
import json
from pathlib import Path

path = Path("tumdev/campus_backend.swagger.json")
spec = json.loads(path.read_text(encoding="utf-8"))
spec["basePath"] = "/v1"
for route in ("/news", "/news/sources", "/events", "/events/sources"):
    for param in spec["paths"][route]["get"]["parameters"]:
        if param["in"] == "query" and param["name"] == "language":
            param.pop("default", None)

# Keep the generator's HTML escaping for descriptions.
output = json.dumps(spec, indent=2, ensure_ascii=False)
for char in "<>&":
    output = output.replace(char, f"\\u{ord(char):04x}")
path.write_text(output + "\n", encoding="utf-8")
PYTHON

echo making sure that all artifacts we don\'t need are cleaned up
rm -f google/api/*.go
rm -f google/api/*.swagger.json

echo maing sure that the generated files are formatted
go fmt tumdev/*.go || exit 1
goimports -w tumdev/*.go || exit 1
buf format -w --path tumdev || exit 1

# clean up the stack
popd > /dev/null
