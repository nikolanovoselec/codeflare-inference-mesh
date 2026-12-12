//go:build !linux

package agent

import (
 "context"
 "io"
 "fmt"
)

func launchStrataProcess(context.Context,string,[]string,[]string,io.Writer)(meshProcess,error){
 return nil,fmt.Errorf("Strata process supervision requires Linux")
}

func startStrataProcess(context.Context,string,[]string,[]string,io.Writer,io.Writer)(meshProcess,error){
 return nil,fmt.Errorf("Strata process supervision requires Linux")
}
