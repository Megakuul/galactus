package main

import (
	"bufio"
	"errors"
	"fmt"
	"strings"
)

func ask(in *bufio.Reader, prompt string) (string, error) {
	fmt.Print(prompt)
	s, err := in.ReadString('\n')
	if s = strings.TrimSpace(s); s != "" {
		return s, nil
	}
	if err == nil {
		err = errors.New("nothing entered")
	}
	return "", err
}
