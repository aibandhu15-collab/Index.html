// Laptop Unlock: unlock and control a Windows laptop from a paired Android phone.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// serviceArg is how Windows starts the background service; see install.
const serviceArg = "service"

func main() {
	if len(os.Args) == 3 && os.Args[1] == "helper" {
		if err := helper(os.Args[2]); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == serviceArg {
		if err := svc.Run(serviceName, newService()); err != nil {
			os.Exit(1)
		}
		return
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		if err := elevate(); err != nil {
			fmt.Println("Administrator permission is needed to continue.")
			pause()
			os.Exit(1)
		}
		return
	}
	menu()
}

var stdin = bufio.NewReader(os.Stdin)

func ask(q string) string {
	fmt.Print(q)
	s, err := stdin.ReadString('\n')
	if err != nil {
		os.Exit(0)
	}
	return strings.TrimSpace(s)
}

func yes(q string) bool { return strings.HasPrefix(strings.ToLower(ask(q+" (y/n) ")), "y") }

func pause() { ask("\nPress Enter to continue...") }

func menu() {
	for {
		fmt.Print("\n=== Laptop Unlock ===\n\n")
		type item struct {
			text string
			f    func() error
		}
		items := []item{{"Install and set up", setup}}
		if installed() {
			items = []item{
				{"Pair a phone", pairPhone},
				{"Remove a phone", removePhone},
				{"Save my Windows password again (after changing it)", savePassword},
				{"Update or repair this installation", install},
				{"Uninstall", uninstall},
				{"AI assistant: set up or switch off", setupAI},
			}
		}
		for i, it := range items {
			fmt.Printf("  %d. %s\n", i+1, it.text)
		}
		fmt.Print("  0. Exit\n\n")
		c := ask("Type a number and press Enter: ")
		if c == "0" {
			return
		}
		var n int
		if _, err := fmt.Sscan(c, &n); err != nil || n < 1 || n > len(items) {
			continue
		}
		if err := items[n-1].f(); err != nil {
			fmt.Printf("\nThat did not work: %v\n", err)
		}
		pause()
	}
}
