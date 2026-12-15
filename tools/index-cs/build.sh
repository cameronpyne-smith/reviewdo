#!/bin/sh
set -e
cd "$(dirname "$0")"
dotnet build index-cs.csproj -c Release -o bin --nologo -v quiet
