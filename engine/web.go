package main

import _ "embed"

//go:embed web/index.html
var indexHTML string

//go:embed cacert.pem
var caBundle string
