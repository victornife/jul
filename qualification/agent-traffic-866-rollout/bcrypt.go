package main

import (
	"fmt"
	"log"

	"golang.org/x/crypto/bcrypt"
)

func main() {
	hash, err := bcrypt.GenerateFromPassword([]byte("disposable-loopback-password"), bcrypt.MinCost)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("fixture-reader:%s\n", hash)
}
