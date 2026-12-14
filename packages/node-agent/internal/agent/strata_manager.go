package agent

import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "net"
 "net/http"
 "os"
 "path/filepath"
 "reflect"
 "slices"
 "strconv"
 "strings"
 "sync"
 "sync/atomic"
 "syscall"
 "time"
)

// StrataManager owns the native Control/engine process group, its preparation,
// and readiness for one direct profile. REQ-RUN-027 / REQ-NODE-018.
type StrataManager struct {
 mu sync.Mutex
 profile ModelProfile
 dataDir string
 release string
 releaseInvalidated bool
 prepared strataProvision
 provision func(context.Context, string, ModelProfile) (strataProvision, error)
 launch meshLauncher
 capturePlacement func(string, []byte) ([]byte, *os.File)
 nativeLog io.Writer
 client *http.Client
 lifetime *strataLifetime
 batchContext context.Context
 cancelBatchContext context.CancelFunc
 state,lastError string
 live NodeMetrics
 compatible *bool
 log runtimeLog
}

type strataLifetime struct {
	cancel           context.CancelFunc
	done             chan struct{}
	proc             meshProcess
	target           string
	timing           atomic.Pointer[strataTimingSample]
	blocked          bool
	stopping         bool
	assignmentPaused bool
	served           bool // This lifetime has published successful live readiness.
	observationEpoch uint64
}

const (
 strataUnloadBackoff = 2 * time.Second
 strataStableServing = 5 * time.Minute
)

var errStrataEngineUnloaded = errors.New("Strata Control reported an unloaded engine")
var errStrataRetry = errors.New("restart unloaded Strata engine")

var _ RuntimeManager = (*StrataManager)(nil)

func NewStrataManager(profile ModelProfile, dataDir string) *StrataManager {
	return NewStrataManagerForRelease(profile, dataDir, "")
}

func NewStrataManagerForRelease(profile ModelProfile, dataDir, tag string) *StrataManager {
	m := newStrataManager(profile, "", "", "", launchStrataProcess)
	m.dataDir = dataDir
	m.release = EffectiveStrataRelease(tag)
	return m
}

func newStrataManager(profile ModelProfile, prepared, control, root string, launch meshLauncher) *StrataManager {
	m := &StrataManager{profile: profile, release: strataBaselineRelease,
		prepared: strataProvision{prepared: prepared, control: control, root: root}, launch: launch, capturePlacement: withStrataPlacementLog, nativeLog: os.Stderr, state: "stopped",
		client: &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	m.provision = func(ctx context.Context, dataDir string, p ModelProfile) (strataProvision, error) {
		return provisionStrata(ctx, dataDir, p, m.release, fetchStrata)
	}
	return m
}

func (m *StrataManager) Runtime()string{return "strata"}
func (m *StrataManager) State()string{m.mu.Lock();defer m.mu.Unlock();return m.state}
func (m *StrataManager) LastError()string{m.mu.Lock();defer m.mu.Unlock();return m.lastError}
func (m *StrataManager) RuntimeErrorDetail()string{return m.log.Detail()}

// RecoveryFailed keeps ordinary reconciliation from resetting the restart budget.
func (m *StrataManager) RecoveryFailed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == "failed" && m.live.StrataRecovery == "failed"
}

func (m *StrataManager) SetState(state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = state
	if state != "ready" {
		m.blockLifetimeLocked()
	}
}

func (m *StrataManager) SetFailure(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = "failed"
	m.lastError = err.Error()
	m.blockLifetimeLocked()
}

func (m *StrataManager) blockLifetimeLocked() {
	m.clearReady()
	m.live.StrataRecovery = ""
	if run := m.lifetime; run != nil {
		run.blocked = true
		run.assignmentPaused = false
	}
}

// InvalidateRelease permanently revokes this manager before a new desired
// release can be observed. An A -> B -> A directive cannot revive stale work.
func (m *StrataManager) InvalidateRelease() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releaseInvalidated = true
	m.state = "stopping"
	m.blockLifetimeLocked()
	m.live = NodeMetrics{}
	if m.lifetime != nil && m.lifetime.proc == nil {
		m.lifetime.cancel()
	}
}

func (m *StrataManager) MatchesRelease(tag string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.releaseInvalidated && m.release == EffectiveStrataRelease(tag)
}

// PauseForReconcile closes ingress and revokes foreground launch pending
// Stop authorization. Only an unblocked process that has served can resume.
func (m *StrataManager) PauseForReconcile(state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = state
	m.clearReady()
	m.live.StrataRecovery = ""
	if run := m.lifetime; run != nil {
		if !run.blocked && !run.stopping && run.served {
			run.assignmentPaused = true
		}
		run.blocked = true
		// Probes already outside the lock cannot publish after a resume.
		run.observationEpoch++
	}
}

// ResumeLiveProfile reopens probing, not ingress. The agent serializes this
// with Stop authorization; Stop and other terminal blocks revoke permission.
func (m *StrataManager) ResumeLiveProfile(profile ModelProfile) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := m.lifetime
	if m.releaseInvalidated || run == nil || !run.assignmentPaused || run.stopping || !m.matchesProfileLocked(profile) {
		return false
	}
	run.assignmentPaused = false
	run.blocked = false
	m.state = "starting"
	return true
}

func (m *StrataManager) TargetURL()string{
 m.mu.Lock();defer m.mu.Unlock()
 if m.lifetime!=nil && m.live.APIReady{return m.lifetime.target};return ""
}

func (m *StrataManager) APIReady()bool{return m.Metrics().APIReady}
func (m *StrataManager) ReadyModels()[]string{return m.Metrics().ReadyModels}

func (m *StrataManager) Metrics()NodeMetrics{
 m.mu.Lock();defer m.mu.Unlock()
 result:=m.live;result.RuntimeKind="strata";result.CudaAvailable=m.compatible;result.RuntimeState=m.state;result.LastError=m.lastError
 result.ReadyModels=slices.Clone(result.ReadyModels)
 result.StrataDecodeSamples=slices.Clone(result.StrataDecodeSamples)
 return result
}

func (m *StrataManager) clearReady(){
 if m.lifetime != nil {m.lifetime.timing.Store(nil)}
 if m.cancelBatchContext != nil {
  m.cancelBatchContext()
  m.batchContext, m.cancelBatchContext = nil, nil
 }
 m.live=NodeMetrics{StrataReleaseVersion:m.live.StrataReleaseVersion, StrataControlVersion:m.live.StrataControlVersion, StrataEngineVersion:m.live.StrataEngineVersion, StrataRecovery:m.live.StrataRecovery}
}

func (m *StrataManager) Start(ctx context.Context)error{
 if err:=ctx.Err();err!=nil{return err}
 m.mu.Lock();defer m.mu.Unlock()
 if m.releaseInvalidated{return fmt.Errorf("Strata manager release was superseded")}
 if m.lifetime!=nil{if m.lifetime.stopping{return ErrStopInProgress};return nil}
 m.log.ResetLifecycle();m.live=NodeMetrics{};m.lastError="";m.state="downloading"
 lifeCtx,cancel:=context.WithCancel(context.Background())
 run:=&strataLifetime{cancel:cancel,done:make(chan struct{})}
 m.lifetime=run
 go m.run(lifeCtx,run,m.profile,m.prepared)
 return nil
}

func (m *StrataManager) run(ctx context.Context,run *strataLifetime,p ModelProfile,prepared strataProvision){
 var runErr error
 retried := false
 defer func(){
  run.cancel()
  m.mu.Lock();defer m.mu.Unlock()
  m.clearReady();m.lifetime=nil
  if m.live.StrataRecovery == "unloaded" { m.live.StrataRecovery = "" }
  switch {
  case run.stopping:m.state="stopped"
  case run.blocked: // Preserve the lifecycle state set by withdrawal.
  default:
   m.state="failed"
   if errors.Is(runErr,ErrRuntimeDependencyMissing){m.state="dependency-missing"}
   if runErr!=nil{
    m.lastError=runErr.Error()
    if retried { m.live.StrataRecovery = "failed" }
    m.live.StrataFailedProfileID=p.ID
    m.live.StrataFailedProfileVersion=p.Version
   }
  }
  close(run.done)
 }()
 if prepared.prepared==""{
  prep,cancel:=context.WithTimeout(ctx,6*time.Hour)
  prepared,runErr=m.provision(prep,m.dataDir,p)
  cancel()
  m.mu.Lock()
  if !m.releaseInvalidated {
   m.live.StrataReleaseVersion=prepared.releaseVersion
   m.live.StrataControlVersion=prepared.controlVersion
   m.live.StrataEngineVersion=prepared.engineVersion
   if runErr==nil || errors.Is(runErr,ErrRuntimeDependencyMissing){compat:=runErr==nil;m.compatible=&compat}
  }
  m.mu.Unlock()
  if runErr!=nil{return}
 }
 for {
  runErr = m.serveStrata(ctx, run, p, prepared, &retried)
  if !errors.Is(runErr, errStrataRetry) { return }
 }
}

func (m *StrataManager) serveStrata(ctx context.Context,run *strataLifetime,p ModelProfile,prepared strataProvision,retried *bool)error{
 rendered,err:=renderStrataProfile(p,prepared.prepared,prepared.root)
 if err!=nil{return err}
 var private struct {Exe string `json:"exe"`; Vision struct{GPU bool `json:"gpu"`} `json:"vision"`; Args []string `json:"args"`}
 if err:=json.Unmarshal(rendered,&private);err!=nil{return err}
 // The native batch engine's INFO model is the launched pack's basename,
 // with spaces replaced by underscores. Control still exposes model_name on its APIs.
 nativePackName:=""
 if private.Exe=="component:strata-q4-lite/strata-q4-lite" {
  for i:=len(private.Args)-2;i>=0;i--{
   if !oneOf(private.Args[i],"--model","--native"){continue}
   if pack:=private.Args[i+1];strings.EqualFold(filepath.Ext(pack),".strata") && !strings.HasPrefix(pack,"--"){
    nativePackName=strings.ReplaceAll(filepath.Base(pack)," ","_")
   }
   break
  }
 }
 visionHint:=""
 if strings.Contains(string(rendered),`"vision":{`){visionHint="cpu";if private.Vision.GPU{visionHint="gpu"}}
 if device:=strataFlagValue(private.Args,"--vision-device");nativePackName!="" && strataFlagValue(private.Args,"--vision")!="" && oneOf(device,"cpu","gpu"){visionHint=device}
 dir,err:=os.MkdirTemp(prepared.root,".serve-");if err!=nil{return err};defer os.RemoveAll(dir)
 cfg:=filepath.Join(dir,"profile.json")
 var observations strataLiveObservations
 var stderr io.Writer=&m.log
 if nativePackName!="" {
  // Control owns its child process log. Point it at a private, per-launch
  // file; never use a path from the prepared config or expose its contents.
  // Control can echo the engine log on failure. Keep that stderr local.
  stderr=m.nativeLog
  rendered,observations.placement.capture=m.capturePlacement(dir,rendered)
  if observations.placement.capture!=nil {defer observations.placement.capture.Close()}
 }
 if err:=writeStrataPrivateFile(cfg,rendered);err!=nil{return err}
 port:=p.Strata.BindPort
 if port==0{
  listener,err:=net.Listen("tcp4","127.0.0.1:0");if err!=nil{return err}
  port=listener.Addr().(*net.TCPAddr).Port;_ = listener.Close()
 }
 portText:=strconv.Itoa(port)
 target:="http://127.0.0.1:"+portText
 ready:=filepath.Join(dir,"ready.json")
 args:=[]string{"serve","--profile",cfg,"--host","127.0.0.1","--port",portText,"--offline","--ready-file",ready}
 env:=prepared.env
 if p.Strata.ExperimentalJointPrefill {
  if nativePackName=="" {return errors.New("joint prefill requires the native Compact engine")}
  // Control v0.2.30 defaults to a 16K aggregate budget, below even one
  // experimental long prompt. Bound the group to four and fit the 262K batch.
  env=append(slices.Clone(env),"STRATA_COALESCE_PREFILL=4","STRATA_COALESCE_TOKENS=1050000","STRATA_COALESCE_WAIT_MS=250")
 }
 // The ready file's time is compared with this launch, not merely its mtime.
 started:=time.Now().Truncate(time.Millisecond)
 m.mu.Lock()
 if ctx.Err()!=nil || run.stopping || run.blocked{m.mu.Unlock();return ctx.Err()}
 proc,err:=m.launch(ctx,prepared.control,args,env,stderr)
 if err!=nil{m.mu.Unlock();return fmt.Errorf("start Strata Control: %w",err)}
 run.proc,run.target=proc,target
 if !run.blocked{m.state="starting"}
 m.mu.Unlock()
 exited:=make(chan error,1)
 go func(){exited<-proc.Wait()}()
 pid,ok:=proc.(interface{PID() int})
 if !ok{_ = proc.Kill();<-exited;return fmt.Errorf("Strata launch PID is unavailable")}
 tick:=time.NewTicker(400*time.Millisecond);defer tick.Stop()
 check:=time.NewTimer(45*time.Minute);defer check.Stop()
 var instance string
 hasReady:=false
 var readySince, unloadedSince time.Time
 var unloadEpoch uint64
 unloadSamples:=0
 for {
  select {
  case err:=<-exited:
   if nativePackName!="" {return errors.New("Strata Control exited. Check the node agent service log for native engine diagnostics")}
   return fmt.Errorf("Strata Control exited: %v",err)
  case <-ctx.Done():
   _ = proc.Kill();<-exited;return ctx.Err()
  case <-check.C:
   _ = proc.Kill();<-exited
   if nativePackName!="" {
    logStrataTimeout(stderr,observations.placement.capture)
    return fmt.Errorf("Strata readiness timed out for %s. Check the node agent service log for native engine diagnostics",p.UpstreamModel)
   }
   return fmt.Errorf("Strata readiness timed out for %s",p.UpstreamModel)
  case <-tick.C:
   m.mu.Lock()
   blocked, observationEpoch := run.blocked, run.observationEpoch
   m.mu.Unlock()
   if blocked || unloadEpoch != observationEpoch { unloadSamples=0; readySince=time.Time{}; unloadEpoch=observationEpoch; observations.decode=strataDecodeObservations{} }
   if blocked { continue }
   id,err:=strataReadyInstance(ready,pid.PID(),port,target,p.UpstreamModel,started)
   var live NodeMetrics
   if err==nil && instance!="" && id!=instance{err=fmt.Errorf("Strata instance changed outside agent supervision")}
   if err==nil {
    instance=id
    live,err=m.pollStrataLive(ctx,target,instance,p,visionHint,nativePackName,&observations)
   }
   m.mu.Lock()
   if !run.blocked && run.observationEpoch == observationEpoch {
    if err!=nil{
     observations.decode=strataDecodeObservations{}
     m.clearReady();m.state="starting";m.lastError=err.Error()
     if hasReady {check.Reset(45*time.Minute);hasReady=false}
     readySince=time.Time{}
     if run.served && errors.Is(err,errStrataEngineUnloaded) {
      m.live.StrataRecovery="unloaded"
      if unloadSamples==0 { unloadedSince=time.Now() }
      unloadSamples++
      if unloadSamples>=3 && time.Since(unloadedSince)>=strataUnloadBackoff {
       // Serialize teardown authorization against withdrawal and release changes.
       // This process cannot be restored by ResumeLiveProfile once killed.
       run.served=false
       if *retried {m.live.StrataRecovery="failed"} else {m.live.StrataRecovery="restarting"}
       killErr:=proc.Kill()
       m.mu.Unlock()
       // Wait before reusing the port. Cancellation remains the owner of the process group.
       if killErr!=nil { run.cancel() }
       <-exited
       m.mu.Lock()
       run.proc=nil
       m.mu.Unlock()
       if killErr!=nil {*retried=true;return fmt.Errorf("Strata recovery could not stop Control after an unload: %w",killErr)}
       if *retried {return errors.New("Strata engine unloaded again before stable serving")}
       *retried=true
       return errStrataRetry
      }
     } else {
      unloadSamples=0
      if m.live.StrataRecovery=="unloaded" {m.live.StrataRecovery=""}
     }
    }else{
     if !hasReady{check.Stop();hasReady=true}
     run.served = true
     // A later poll must not hide an attribution error from an active lease.
     if sample:=observations.timing; sample!=nil && sample.invalidAt.IsZero() {
      if prior:=run.timing.Load(); prior!=nil {sample.invalidAt=prior.invalidAt}
     }
     run.timing.Store(observations.timing)
     unloadSamples=0
     if readySince.IsZero() {readySince=time.Now()}
     if *retried && time.Since(readySince)>=strataStableServing {*retried=false}
     live.StrataReleaseVersion=m.live.StrataReleaseVersion
     live.StrataControlVersion=m.live.StrataControlVersion
     live.StrataEngineVersion=m.live.StrataEngineVersion
     switch m.live.StrataRecovery {
     case "restarting", "recovered": live.StrataRecovery="recovered"
     }
     m.live=live;m.state="ready";m.lastError=""
    }
   }
   m.mu.Unlock()
  }
 }
}

func (m *StrataManager) Stop(ctx context.Context)error{
 m.mu.Lock()
 run:=m.lifetime
 if run==nil{m.state="stopped";m.clearReady();m.live.StrataRecovery="";m.mu.Unlock();return nil}
 if run.stopping{m.mu.Unlock();return ErrStopInProgress}
 run.stopping=true;m.state="stopping";m.blockLifetimeLocked()
 proc:=run.proc
 m.mu.Unlock()
 if proc==nil{run.cancel()}else if err:=proc.Signal(syscall.SIGTERM);err!=nil{_ = proc.Kill()}
 timer:=time.NewTimer(6*time.Second);defer timer.Stop()
 select{
 case <-run.done:return nil
 case <-timer.C:run.cancel()
 case <-ctx.Done():run.cancel();return ctx.Err()
 }
 select{case <-run.done:return nil;case <-ctx.Done():return ctx.Err()}
}

func (m *StrataManager) Restart(ctx context.Context)error{
 if err:=m.Stop(ctx);err!=nil{return err};return m.Start(ctx)
}

func (m *StrataManager) RestartWithProfile(ctx context.Context,p ModelProfile)error{
 if err:=m.Stop(ctx);err!=nil{return err}
 m.mu.Lock();m.profile=p;m.mu.Unlock()
 return m.Start(ctx)
}

func strataReadyInstance(file string,pid,port int,target,model string,started time.Time)(string,error){
 fail:=func()(string,error){return "",fmt.Errorf("waiting for Strata ready record from this launch")}
 f,err:=os.Open(file);if err!=nil{return fail()};defer f.Close()
 var rec struct {
  Schema int `json:"schema_version"`
  PID int `json:"pid"`
  Port int `json:"bound_port"`
  Host string `json:"bound_host"`
  URL string `json:"api_url"`
  Instance string `json:"instance_id"`
  Model string `json:"model_id"`
  APIState string `json:"api_state"`
  ModelState string `json:"model_state"`
  Created float64 `json:"created_at"`
 }
 if err:=json.NewDecoder(io.LimitReader(f,4096)).Decode(&rec);err!=nil{return fail()}
 if rec.Schema!=1 || rec.PID!=pid || rec.Port!=port || rec.Host!="127.0.0.1" || rec.URL!=target || rec.Instance=="" || rec.Model!=model || rec.APIState!="ready" || rec.ModelState!="ready" || rec.Created<float64(started.UnixMilli())/1000{return fail()}
 return rec.Instance,nil
}

func (m *StrataManager) strataProbe(ctx context.Context,target,path string,out any)error{
 req,err:=http.NewRequestWithContext(ctx,http.MethodGet,target+path,nil);if err!=nil{return err}
 r,err:=m.client.Do(req);if err!=nil{return err};defer r.Body.Close()
 if r.StatusCode!=http.StatusOK{return fmt.Errorf("Strata %s returned HTTP %d",path,r.StatusCode)}
 return json.NewDecoder(io.LimitReader(r.Body,2<<20)).Decode(out)
}

type strataStatus struct {
 Service string `json:"service"`
 Model string `json:"model"`
 Loaded bool `json:"loaded"`
 Context struct {Max int `json:"max_positions"`} `json:"context"`
 Activity struct {InFlight int `json:"in_flight"`} `json:"activity"`
 Vision struct {Enabled bool `json:"enabled"`; Available bool `json:"available"`; Error *string `json:"error"`} `json:"vision"`
 Concurrency struct {Serving int `json:"serving"`} `json:"concurrency"`
}

type strataLiveObservations struct {
 placement strataPlacementObservation
 decode strataDecodeObservations
 timing *strataTimingSample
}

func (m *StrataManager) pollStrataLive(ctx context.Context,target,instance string,p ModelProfile,visionHint,nativePackName string,observations *strataLiveObservations)(NodeMetrics,error){
 before:=strataPlacementLogInfo(observations.placement.capture)
 fail:=func(why string)(NodeMetrics,error){return NodeMetrics{},fmt.Errorf("Strata not ready: %s",why)}
 var list struct {Data []struct {
  ID string `json:"id"`
  Status struct{Value string `json:"value"`} `json:"status"`
  Max int `json:"max_model_len"`
  Arch struct{Modalities []string `json:"input_modalities"`} `json:"architecture"`
 } `json:"data"`}
 if err:=m.strataProbe(ctx,target,"/v1/models",&list);err!=nil{return fail(err.Error())}
 if list.Data!=nil && len(list.Data)==0 {
  var status struct {
   Service string `json:"service"`
   Model string `json:"model"`
   Loaded *bool `json:"loaded"`
   Activity struct {InFlight *int `json:"in_flight"`} `json:"activity"`
  }
  if err:=m.strataProbe(ctx,target,"/v1/status",&status);err==nil && status.Service=="strata" && status.Model==p.UpstreamModel && status.Loaded!=nil && !*status.Loaded && status.Activity.InFlight!=nil && *status.Activity.InFlight==0 {
   return NodeMetrics{},errStrataEngineUnloaded
  }
 }
 if len(list.Data)!=1{return fail("expected one served model")};model:=list.Data[0]
 if model.ID!=p.UpstreamModel || model.Status.Value!="loaded" {return fail("served model identity or state differs")}
 var status strataStatus
 if err:=m.strataProbe(ctx,target,"/v1/status",&status);err!=nil{return fail(err.Error())}
 if status.Service!="strata" || !status.Loaded || status.Model!=p.UpstreamModel{return fail("status does not identify the loaded model")}
 ctxMax:=min(model.Max,status.Context.Max)
 if ctxMax < max(strataMinContext, strataContext(p)) { return fail("effective context is below the Strata minimum or requested window") }
 if p.Strata.Parallel>0 && status.Concurrency.Serving>0 && status.Concurrency.Serving!=p.Strata.Parallel{return fail("effective parallelism differs")}
 var metrics struct {
  Engine struct {Model string `json:"model"`; Drafting string `json:"drafting"`; Images json.RawMessage `json:"images"`; VisionDevice string `json:"vision_device"`; VisionNote string `json:"vision_note"`; Generation json.RawMessage `json:"gen"`; VRAMExperts json.RawMessage `json:"vram_experts"`; HostExperts json.RawMessage `json:"host_experts"`} `json:"engine"`
  Live json.RawMessage `json:"live"`
  Hardware json.RawMessage `json:"hardware"`
 }
 if err:=m.strataProbe(ctx,target,"/metrics",&metrics);err!=nil{return fail(err.Error())}
 sampledAt:=time.Now()
 observations.timing=nil
 var telemetry struct{
  Instance struct{ID string `json:"id"`; State string `json:"state"`} `json:"instance"`
  Activity json.RawMessage `json:"activity"`
  Work json.RawMessage `json:"work"`
 }
 if err:=m.strataProbe(ctx,target,"/v1/telemetry",&telemetry);err!=nil{return fail(err.Error())}
 if telemetry.Instance.ID!=instance{return fail("telemetry instance ID does not match the supervised launch")}
 if telemetry.Instance.State!="ready"{return fail("telemetry instance state is not ready")}
 if nativePackName!="" && p.Strata.Parallel==4 {
  sample:=&strataTimingSample{at:time.Now()}
  if len(telemetry.Activity)!=0 {
   if err:=json.Unmarshal(telemetry.Activity,&sample.snapshot.Activity); err!=nil || !sample.snapshot.validActivity(float64(sample.at.UnixNano())/1e9) {
    sample.invalidAt=sample.at
    sample.snapshot.Activity.LastSeq=nil
   } else {
    if len(telemetry.Work)!=0 && json.Unmarshal(telemetry.Work,&sample.snapshot.Work)!=nil {sample.snapshot.Work.Requests=nil}
   }
  }
  observations.timing=sample
 }
 if metrics.Engine.Model!=p.UpstreamModel && (nativePackName=="" || metrics.Engine.Model!=nativePackName){return fail("engine model name does not match the profile or its launched native pack")}
 draft:=metrics.Engine.Drafting
 // An explicit choice must match the engine, which may fall back.
 if asked:=p.Strata.Drafting;!oneOf(asked,"","auto") && (draft!=asked && !(asked=="off" && draft=="")){return fail("effective drafter differs from explicit selection")}
 if draft=="" && p.Strata.Drafting=="off" {draft="off"}
 if !oneOf(draft,"off","mtp","dflash2") {draft=""}
 image:=slices.Contains(model.Arch.Modalities,"image")
 if image!=(status.Vision.Available && status.Vision.Enabled) || status.Vision.Error!=nil{return fail("vision reports inconsistent live state")}
 // Control 0.1.78 omits native Qwen4 from has_vision(), which feeds both public
 // endpoints. Native engine INFO overlays /metrics with an integer images flag:
 // 1 confirms an active reader, unlike Control's boolean capability summary.
 if nativePackName!="" {
  switch string(metrics.Engine.Images){
  case "1":image=true
  case "0":if image{return fail("vision reports inconsistent live state")}
  }
  if p.Strata.Vision=="cpu" && string(metrics.Engine.Images)!="1"{return fail("native CPU vision requires active engine reader evidence")}
 }
 vision:="off"
 if image {
  switch {
  case nativePackName!="" && metrics.Engine.VisionDevice!="":
   vision=""
   if oneOf(metrics.Engine.VisionDevice,"cpu","gpu"){vision=metrics.Engine.VisionDevice}
  case nativePackName=="" && metrics.Engine.VisionNote!="":vision="cpu"
  case oneOf(metrics.Engine.VisionDevice,"cpu","gpu"):vision=metrics.Engine.VisionDevice
  // CPU mode is forced by the managed launch, but only evidence of a live
  // reader (above) can establish readiness. Never infer GPU from a launch flag.
  case visionHint=="cpu":vision="cpu"
  default:vision="" // active capability is visible, but the pinned endpoint did not prove the device
  }
 }
 if asked:=p.Strata.Vision;!oneOf(asked,"","auto") && vision!=asked{return fail("effective vision differs from explicit selection")}
 var observed *StrataPlacement
 var decodeSamples []StrataDecodeSample
 if nativePackName!="" {
  p:=StrataPlacement{VRAMExperts:strataPlacementNumber(string(metrics.Engine.VRAMExperts)),NonVRAMExperts:strataPlacementNumber(string(metrics.Engine.HostExperts))}
  generation:=strataPlacementNumber(string(metrics.Engine.Generation))
  observations.placement.apply(before,generation,&p)
  decodeSamples=observations.decode.observe(sampledAt,generation,metrics.Live,metrics.Hardware)
  if p!=(StrataPlacement{}) {observed=&p}
 }
 return NodeMetrics{StrataPlacement:observed,StrataDecodeSamples:decodeSamples,LoadedModel:p.UpstreamModel,LoadedProfileID:p.ID,LoadedProfileVersion:p.Version,ReadyModels:[]string{p.UpstreamModel},APIReady:true,StrataContextWindow:ctxMax,StrataDrafting:draft,StrataVision:vision},nil
}

func (m *StrataManager) Inflight(ctx context.Context)int{
 m.mu.Lock();target:="";if m.lifetime!=nil{target=m.lifetime.target};m.mu.Unlock()
 if target==""{return 0}
 var status strataStatus
 if m.strataProbe(ctx,target,"/v1/status",&status)!=nil || status.Service!="strata"{return 0};return status.Activity.InFlight
}

// MatchesProfile binds both the proxy and heartbeat to the running desired
// generation, including same-version setting changes.
func (m *StrataManager) MatchesProfile(p ModelProfile) bool {
 m.mu.Lock();defer m.mu.Unlock()
 return m.matchesProfileLocked(p)
}

func (m *StrataManager) matchesProfileLocked(p ModelProfile) bool {
 return p.Runtime=="strata" && p.ID==m.profile.ID && p.Version==m.profile.Version && p.ContextWindow==m.profile.ContextWindow && p.UpstreamModel==m.profile.UpstreamModel && p.SourceMode==m.profile.SourceMode && p.MeshLLM.Split==m.profile.MeshLLM.Split && reflect.DeepEqual(p.Strata,m.profile.Strata)
}
