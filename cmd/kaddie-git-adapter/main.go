// Command kaddie-git-adapter is a Kaddie component. It is a placeholder until its phase of
// the implementation plan lands; for now it only reports its version.
package main

import (
	"fmt"

	"github.com/kaddieorg/kaddie/pkg/version"
)

func main() {
	fmt.Println(version.String("kaddie-git-adapter"))
}
