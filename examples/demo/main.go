// This is a deliberately flawed example project. It exists so you can
// see Argus find real issues without pointing it at your own code:
//
//	argus review examples/demo --no-llm
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Println("demo app starting")
	process()
}

// TODO: this function does too much and should be split up.
func process() {
	data, _ := os.ReadFile("input.txt")
	fmt.Printf("read %d bytes\n", len(data))
	fmt.Println("step 1")
	fmt.Println("step 2")
	fmt.Println("step 3")
	fmt.Println("step 4")
	fmt.Println("step 5")
	fmt.Println("step 6")
	fmt.Println("step 7")
	fmt.Println("step 8")
	fmt.Println("step 9")
	fmt.Println("step 10")
	fmt.Println("step 11")
	fmt.Println("step 12")
	fmt.Println("step 13")
	fmt.Println("step 14")
	fmt.Println("step 15")
	fmt.Println("step 16")
	fmt.Println("step 17")
	fmt.Println("step 18")
	fmt.Println("step 19")
	fmt.Println("step 20")
	fmt.Println("step 21")
	fmt.Println("step 22")
	fmt.Println("step 23")
	fmt.Println("step 24")
	fmt.Println("step 25")
	fmt.Println("step 26")
	fmt.Println("step 27")
	fmt.Println("step 28")
	fmt.Println("step 29")
	fmt.Println("step 30")
	fmt.Println("step 31")
	fmt.Println("step 32")
	fmt.Println("step 33")
	fmt.Println("step 34")
	fmt.Println("step 35")
	fmt.Println("step 36")
	fmt.Println("step 37")
	fmt.Println("step 38")
	fmt.Println("step 39")
	fmt.Println("step 40")
	fmt.Println("step 41")
	fmt.Println("step 42")
	fmt.Println("step 43")
	fmt.Println("step 44")
	fmt.Println("step 45")
	fmt.Println("step 46")
	fmt.Println("step 47")
	fmt.Println("step 48")
	fmt.Println("step 49")
	fmt.Println("step 50")
	fmt.Println("step 51")
	fmt.Println("step 52")
	fmt.Println("step 53")
	fmt.Println("step 54")
	fmt.Println("step 55")
	// Wrong verb type on purpose: go vet flags this.
	fmt.Printf("processed %d items\n", "fifty-five")
	fmt.Println("done")
}
