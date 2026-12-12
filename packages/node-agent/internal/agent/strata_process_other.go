//go:build !linux

package agent

import (
 "context"
 "io"
 "fmt"
)

func prepareStrataStorage(string) (string, error) {
 return "", fmt.Errorf("Strata storage requires Linux")
}

func launchStrataProcess(context.Context,string,[]string,[]string,io.Writer)(meshProcess,error){
 return nil,fmt.Errorf("Strata process supervision requires Linux")
}

func startStrataProcess(context.Context,string,[]string,[]string,io.Writer,io.Writer)(meshProcess,error){
 return nil,fmt.Errorf("Strata process supervision requires Linux")
}
