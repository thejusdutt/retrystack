// Command fetch GETs a URL and prints the body. With -wait it keeps trying
// until the server answers 200 (for start-up), then prints once.
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

func main() {
	wait := flag.Duration("wait", 0, "keep trying for this long until a 200")
	flag.Parse()
	url := flag.Arg(0)
	deadline := time.Now().Add(*wait)
	for {
		resp, err := http.Get(url)
		if err == nil && resp.StatusCode == 200 {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			fmt.Print(string(b))
			return
		}
		if err == nil {
			resp.Body.Close()
		}
		if time.Now().After(deadline) {
			fmt.Fprintln(os.Stderr, "fetch failed:", url, err)
			os.Exit(1)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
