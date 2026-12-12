//go:build !linux

package agent

import (
 "context"
 "io"
 "fmt"
 "os"
)

func prepareStrataStorage(string, string, uint32) (string, error) {
 return "", fmt.Errorf("Strata storage requires Linux")
}

func openStrataLegacyArchive(string) (*os.File, error) {
 return nil, fmt.Errorf("Strata storage requires Linux")
}

func launchStrataProcess(context.Context,string,[]string,[]string,io.Writer)(meshProcess,error){
 return nil,fmt.Errorf("Strata process supervision requires Linux")
}

func startStrataProcess(context.Context,string,[]string,[]string,io.Writer,io.Writer)(meshProcess,error){
 return nil,fmt.Errorf("Strata process supervision requires Linux")
}
