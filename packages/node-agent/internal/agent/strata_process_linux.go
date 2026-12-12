package agent

import (
 "context"
 "io"
 "os"
 "os/exec"
 "path/filepath"
 "syscall"
 "time"
)

type strataProcess struct{ cmd *exec.Cmd }
func (p strataProcess) PID()int{return p.cmd.Process.Pid}
func (p strataProcess) Signal(s os.Signal)error{return syscall.Kill(-p.PID(),s.(syscall.Signal))}
func (p strataProcess) Kill()error{return p.Signal(syscall.SIGKILL)}
func (p strataProcess) Wait()error{err:=p.cmd.Wait();_ = p.Kill();return err}

func launchStrataProcess(ctx context.Context,binary string,args,env []string,stderr io.Writer)(meshProcess,error){
 return startStrataProcess(ctx,binary,args,env,os.Stdout,stderr)
}

func startStrataProcess(ctx context.Context,binary string,args,env []string,stdout,stderr io.Writer)(meshProcess,error){
 cmd:=exec.CommandContext(ctx,binary,args...)
 cmd.SysProcAttr=&syscall.SysProcAttr{Setpgid:true}
 cmd.Dir=filepath.Dir(binary)
 cmd.Env,cmd.Stdout,cmd.Stderr=env,stdout,stderr
 p:=strataProcess{cmd}
 cmd.Cancel=p.Kill
 cmd.WaitDelay=2*time.Second
 if err:=cmd.Start();err!=nil{return nil,err};return p,nil
}
