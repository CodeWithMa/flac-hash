package main

import (
	"fmt"
	"os"

	_ "github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	fmt.Fprintln(os.Stderr, "flac-hashd: not implemented yet")
	os.Exit(1)
}
