package main

import (
	"fmt"
	"github.com/lawnect/sandboxer/internal/guestimage"
	"os"
)

func main() {
	if err := guestimage.Main(os.Args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
