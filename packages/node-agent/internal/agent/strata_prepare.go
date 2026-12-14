package agent

import (
 "bufio"
 "bytes"
 "context"
 "encoding/json"
 "fmt"
 "io"
 "os"
 "path/filepath"
 "strconv"
 "strings"
 "time"
)

const strataMetadataTimeout=30*time.Second
const strataServiceStorage = "/srv/inference-mesh-strata"

// StrataProvision carries the private prepared profile and verified installed
// pair used by one foreground launch. Methods below do not accept router paths.
type strataProvision struct {
 control, prepared, root string
 releaseVersion, controlVersion, engineVersion string
 env []string
}

func provisionStrata(ctx context.Context,dataDir string,p ModelProfile,release string,download strataDownload)(result strataProvision,err error){
 m,err:=validateStrataProfile(p);if err!=nil{return result,err}
 if m.repo != "" && !strataCommit.MatchString(p.Strata.ResolvedRevision) {return result,fmt.Errorf("Strata custom source is missing its assigned Hub commit")}
 devices,err:=strataHardware(ctx,p.Strata.GPU);if err!=nil{return result,fmt.Errorf("%w: %v",ErrRuntimeDependencyMissing,err)}
 if dataDir==""{return result,fmt.Errorf("Strata requires agent-owned storage")}
 release=EffectiveStrataRelease(release)
 controlPin,enginePin,err:=selectStrataRelease(ctx,release,m.family,download)
 if err!=nil{return result,fmt.Errorf("%w: %v",ErrRuntimeDependencyMissing,err)}
 if err:=checkStrataEngineHardware(enginePin,devices);err!=nil{return result,fmt.Errorf("%w: %v",ErrRuntimeDependencyMissing,err)}
 state,err:=filepath.Abs(filepath.Join(dataDir,"strata"));if err!=nil{return result,err}
 if err:=os.MkdirAll(state,0700);err!=nil{return result,err}
 state,err=filepath.EvalSymlinks(state);if err!=nil{return result,err}
 return provisionStrataAt(ctx,state,strataServiceStorage,0,p,m,release,controlPin,enginePin,download)
}

// Provision from the canonical state path using already selected package pins.
func provisionStrataAt(ctx context.Context,state,service string,serviceParentUID uint32,p ModelProfile,m strataModel,release string,controlPin,enginePin strataPackage,download strataDownload)(result strataProvision,err error){
 root,err:=prepareStrataStorage(state,service,serviceParentUID);if err!=nil{return result,fmt.Errorf("%w: %v",ErrRuntimeDependencyMissing,err)}
 controlDir,err:=installStrataControl(ctx,root,state,controlPin,download);if err!=nil{return result,fmt.Errorf("%w: %v",ErrRuntimeDependencyMissing,err)}
 result.control=filepath.Join(controlDir,"bin","strata")
 result.controlVersion=controlPin.version
 components,err:=installStrataEngine(ctx,root,state,result.control,enginePin,m.family!="qwen",download);if err!=nil{return result,fmt.Errorf("%w: %v",ErrRuntimeDependencyMissing,err)}
 result.engineVersion=enginePin.version
 result.releaseVersion=release
 result.root=root

 var plan strataHubPlan
 if m.repo!="" {
  plan,err=loadStrataHubPlan(ctx,root,m,p)
  if err!=nil{return result,fmt.Errorf("Strata model selection: %w",err)}
 }
 // Preserve existing prepared caches for the exact built-in engine bytes.
 // Other engines are keyed by digest, not by a possibly reused version label.
 engineIdentity:=enginePin.sha256
 if enginePin.sha256==strataShapeEngine.sha256 || enginePin.sha256==strataGenericEngine.sha256 {
  engineIdentity=enginePin.version
 }
 identity:=strataIdentity(struct{ Control,Engine,Family,Build,Repo string; Plan strataHubPlan }{controlPin.sha256,engineIdentity,m.family,m.build,m.repo,plan})
 data:=filepath.Join(root,"models",identity)
 // The immutable model/scratch directory is shared. Setup's private home and
 // saved configs are separated by preparation options, avoiding carry-over.
 optionKey:=strataIdentity(p.Strata)
 install:=filepath.Join(data,"setup",optionKey)
 if err:=os.MkdirAll(install,0700);err!=nil{return result,err}
 result.env=strataEnv(root,install,components)
 prepared:=filepath.Join(install,"prepared.json")
 if err:=ctx.Err();err!=nil{return result,err}

 files:=map[string]string{}
 for _,role:=range []string{"shard1","shard2","projector","mtpFile"} {
  if f,ok:=plan.Files[role];ok {
   local,e:=fetchStrataHubFile(ctx,root,m.repo,plan.Revision,f);if e!=nil{return result,fmt.Errorf("Strata model download: %w",e)}
   files[role]=local
  }
 }
 reuse, err := reuseStrataPreparation(ctx, p, prepared, root, data)
 if err != nil {return result, err}
 if reuse {result.prepared=prepared;return result,nil}
 sourceCfg,err:=prepareStrataModel(ctx,p,m,controlDir,result.control,root,data,install,result.env,files);if err!=nil{return result,fmt.Errorf("Strata model setup: %w",err)}
 var cfg map[string]any
 if err:=json.Unmarshal(sourceCfg,&cfg);err!=nil{return result,err}
 rendered,err:=renderStrataConfig(p,cfg,root)
 if err!=nil{return result,err}
 verified,err:=snapshotStrataPreparation(ctx,rendered,root)
 if err!=nil{return result,err}
 stamp,err:=json.Marshal(verified)
 if err!=nil{return result,err}
 if err:=writeStrataPrivateFile(prepared,sourceCfg);err!=nil{return result,err}
 if err:=writeStrataPrivateFile(prepared+".verified",stamp);err!=nil{return result,err}
 result.prepared=prepared;return result,nil
}

func installStrataControl(ctx context.Context,root,state string,pin strataPackage,download strataDownload)(string,error){
 dir:=filepath.Join(root,"control-"+pin.sha256)
 archive,err:=pin.archive(ctx,root,state,download);if err!=nil{return "",err}
 if verifyInstalledStrataControl(ctx,archive,dir){return dir,nil}
 if err:=ctx.Err();err!=nil{return "",err}
 stage,err:=os.MkdirTemp(root,".control-");if err!=nil{return "",err};defer os.RemoveAll(stage)
 if err:=extractStrataControl(ctx,archive,stage,pin.unpacked);err!=nil{return "",fmt.Errorf("extract Strata Control: %w",err)}
 if !validStrataControl(stage){return "",fmt.Errorf("verified Strata Control archive has an unexpected layout")}
 if err:=publishStrataDir(dir,stage);err!=nil{return "",err};return dir,nil
}

func validStrataControl(dir string)bool{
 for _,f:=range []string{"bin/strata","python/bin/python3.12","setup.py","strata.py"}{
  p,err:=ownedStrataPath(filepath.Join(dir,f),dir);if err!=nil{return false}
  st,err:=os.Stat(p);if err!=nil || !st.Mode().IsRegular() || st.Size()==0 || (strings.Contains(f,"bin/") && st.Mode()&0100==0){return false}
 };return true
}

func publishStrataDir(dir,stage string)error{
 if _,err:=os.Lstat(dir);os.IsNotExist(err){return os.Rename(stage,dir)}else if err!=nil{return err}
 // Only move the invalid cache aside once its replacement is complete.
 backup,err:=os.MkdirTemp(filepath.Dir(stage),".strata-invalid-");if err!=nil{return err}
 old:=filepath.Join(backup,"previous")
 if err:=os.Rename(dir,old);err!=nil{_ = os.Remove(backup);return err}
 if err:=os.Rename(stage,dir);err!=nil{
  if restore:=os.Rename(old,dir);restore!=nil{return fmt.Errorf("publish Strata replacement: %v; restore from %s: %w",err,old,restore)}
  _ = os.Remove(backup);return err
 }
 return os.RemoveAll(backup)
}

func installStrataEngine(ctx context.Context,root,state,control string,pin strataPackage,shaped bool,download strataDownload)(string,error){
 dir:=filepath.Join(root,"components-"+pin.sha256)
 if verifiedStrataEngine(ctx,dir,pin,shaped){return dir,nil}
 archive,err:=pin.archive(ctx,root,state,download);if err!=nil{return "",err}
 stage,err:=os.MkdirTemp(root,".components-");if err!=nil{return "",err};defer os.RemoveAll(stage)
 installer,err:=os.MkdirTemp(root,".engine-install-");if err!=nil{return "",err};defer os.RemoveAll(installer)
 if err:=runStrataCommand(ctx,control,[]string{"components","install-file",archive,"--output","json"},strataEnv(root,installer,stage),io.Discard);err!=nil{return "",fmt.Errorf("install signed Strata engine %s: %w",pin.version,err)}
 if !verifiedStrataEngine(ctx,stage,pin,shaped){return "",fmt.Errorf("Strata installer did not publish the pinned engine manifest and programs")}
 if err:=publishStrataDir(dir,stage);err!=nil{return "",err};return dir,nil
}

func verifiedStrataEngine(ctx context.Context,dir string,p strataPackage,shaped bool)bool{
 base:=dir
 programs:=[]string{"strata"}
 if shaped {base=filepath.Join(dir,"shapes","q4_lite");programs=append(programs,"strata-q4-lite")}
 base=filepath.Join(base,"engine",p.version+"-linux-x86_64-cuda-cuda13")
 manifest:=filepath.Join(base,"engine-component.json")
 if !matchesStrataDigest(ctx,manifest,-1,p.manifest){return false}
 b,err:=os.ReadFile(manifest);if err!=nil{return false}
 var meta struct {Files []struct{Path string `json:"path"`; Size int64 `json:"bytes"`; SHA string `json:"sha256"`} `json:"files"`}
 if err:=json.Unmarshal(b,&meta);err!=nil || len(meta.Files)==0{return false}
 for _,f:=range meta.Files {
  if !filepath.IsLocal(f.Path) || !matchesStrataDigest(ctx,filepath.Join(base,f.Path),f.Size,f.SHA){return false}
 }
 for _,name:=range programs {
  stat,err:=os.Stat(filepath.Join(base,name));if err!=nil || !stat.Mode().IsRegular() || stat.Mode()&0100==0{return false}
 }
 return true
}

func runStrataCommand(ctx context.Context,binary string,args,env []string,stdout io.Writer)error{
 proc,err:=startStrataProcess(ctx,binary,args,env,stdout,os.Stderr);if err!=nil{return err}
 err=proc.Wait();if ctx.Err()!=nil{return ctx.Err()};return err
}

func prepareStrataModel(ctx context.Context,p ModelProfile,m strataModel,controlDir,control,root,data,install string,env []string,files map[string]string)([]byte,error){
 s:=p.Strata
 python:=filepath.Join(controlDir,"python","bin","python3.12")
 args:=[]string{filepath.Join(controlDir,"setup.py"),"--yes","--no-start","--output","jsonl","--data-dir",data,"--family",m.family,"--model",m.build,"--backend","cuda","--cuda","13","--no-browser"}
 if ctx:=strataContext(p);ctx>0{args=append(args,"--context",strconv.Itoa(ctx))}
 if s.GPU!=nil{args=append(args,"--gpu",strconv.Itoa(*s.GPU))}
 if s.Parallel>0{args=append(args,"--parallel",strconv.Itoa(s.Parallel))}
 if !oneOf(s.KV,"","auto"){args=append(args,"--kv",s.KV)}
 if s.Loop!=nil{word:="off";if *s.Loop{word="on"};args=append(args,"--loop",word)}
 if !oneOf(s.Effort,"","auto"){args=append(args,"--effort",s.Effort)}
 if s.VisionTokens!=nil{args=append(args,"--vision-tokens",strconv.Itoa(*s.VisionTokens))}
 vision:=s.Vision
 if m.repo!="" && files["projector"]==""{vision="off"}
 switch vision{case "off":args=append(args,"--vision","no");case "cpu","gpu":args=append(args,"--vision",vision)}
 switch s.Drafting {
 case "off","dflash2":args=append(args,"--mtp","off")
 case "mtp":if m.repo=="" || (files["mtpFile"]=="" && strings.HasPrefix(m.build,"GSQ-RCO-")){args=append(args,"--mtp","on")}else{args=append(args,"--mtp","off")}
 default:if m.repo!="" && !strings.HasPrefix(m.build,"GSQ-RCO-"){args=append(args,"--mtp","off")}
 }
 if m.repo!="" {
  // Supply an otherwise empty directory so setup cannot discover different
  // shards or companions by scanning a shared cache. The exact files are
  // mapped by role. Custom assets never fall back to stock model weights.
  own:=filepath.Join(data,"own-files");if err:=os.MkdirAll(own,0700);err!=nil{return nil,err}
  args=append(args,"--gguf-dir",own,"--custom-label","Mesh-"+filepath.Base(data)[:24])
  for _,role:=range []struct{wire,setup string}{{"shard1","shard1"},{"shard2","shard2"},{"projector","mmproj"},{"mtpFile","mtp"}}{
   if local:=files[role.wire];local!=""{args=append(args,"--gguf-file",role.setup+"="+local)}
  }
  if s.Drafting=="mtp" && files["mtpFile"]=="" && !strings.HasPrefix(m.build,"GSQ-RCO-"){return nil,fmt.Errorf("custom Strata MTP requires a verified mtpFile companion")}
 }
 // Control 0.1.79 can auto-convert native tiers for the main engine. Mesh's
 // native profile uses the standalone host, which supports its slot settings.
 // Control serves the route saved in the run config, so pin it only at setup.
 setupEnv:=env
 if m.pack {setupEnv=append(append([]string(nil),env...),"STRATA_QWEN4_ON_MAIN=0")}
 r,w:=io.Pipe()
 run:=make(chan error,1)
 go func(){err:=runStrataCommand(ctx,python,args,setupEnv,w);_ = w.CloseWithError(err);run<-err}()
 defer r.Close()
 scanner:=bufio.NewScanner(r);scanner.Buffer(make([]byte,4096),1<<20)
 var config string
 var diagnostic string
 for scanner.Scan(){
  var event struct{ Event string `json:"event"`; ExitCode *int `json:"exit_code"`; RunConfig string `json:"run_config"`; Message string `json:"message"` }
  if json.Unmarshal(scanner.Bytes(),&event)!=nil{continue}
  if event.Event=="error"{diagnostic=event.Message}
  if event.Event=="done" && event.ExitCode!=nil && *event.ExitCode==0{config=event.RunConfig}
 }
 scanErr:=scanner.Err();_ = r.Close()
 setupFailure:=func(cause error)error{
  if diagnostic==""{return fmt.Errorf("build %s: %w. Check the node agent service log for setup output",m.build,cause)}
  return fmt.Errorf("build %s: %w (%s)",m.build,cause,diagnostic)
 }
 if err:=<-run;err!=nil{return nil,setupFailure(err)}
 if scanErr!=nil{return nil,setupFailure(scanErr)}
 if config==""{return nil,setupFailure(fmt.Errorf("Strata setup did not return a completion record with a run config"))}
 config,err:=ownedStrataPath(config,install);if err!=nil{return nil,setupFailure(fmt.Errorf("Strata setup did not return an owned run config: %w",err))}
 cfg,err:=readStrataConfig(config);if err!=nil{return nil,setupFailure(fmt.Errorf("read Strata setup run config: %w",err))}
 if cfg==nil{return nil,setupFailure(fmt.Errorf("Strata setup returned an empty run config"))}
 if files["mtpFile"]!="" && oneOf(s.Drafting,"","auto","mtp") {
  // Pinned setup maps the GGUF's MTP role, but the CUDA setup route
  // converts either the embedded or stock draft layer itself. Build the
  // explicitly selected companion using the publisher's same runtime tool.
  rt:=filepath.Join(install,"own-mtp-rt")
  if err:=runStrataCommand(ctx,python,[]string{filepath.Join(controlDir,"tools","mtp_rt.py"),"--gguf",files["mtpFile"],"--out",rt},env,io.Discard);err!=nil{return nil,fmt.Errorf("prepare exact Strata MTP companion: %w. Check the node agent service log for MTP converter output",err)}
  dense,err:=ownedStrataPath(filepath.Join(rt,"dense.bin"),root)
  if err!=nil{return nil,fmt.Errorf("Strata MTP companion did not produce its runtime: %w. Check the node agent service log for MTP converter output",err)}
  info,err:=os.Stat(dense)
  if err!=nil{return nil,fmt.Errorf("read Strata MTP converter output: %w. Check the node agent service log for MTP converter output",err)}
  if !info.Mode().IsRegular() || info.Size()==0{return nil,fmt.Errorf("prepared Strata MTP payload is not a nonempty file. Check the node agent service log for MTP converter output")}
  cfg["qwen4_mtp"]=rt;cfg["qwen4_mtp_mode"]="on";delete(cfg,"mtp")
 }
 if s.Drafting=="dflash2" {
  var out bytes.Buffer
  if err:=runStrataCommand(ctx,control,[]string{"drafting","fetch","--config",config,"--mode","dflash2","--data-dir",data,"--output","json"},env,&out);err!=nil{return nil,fmt.Errorf("fetch pinned Strata DFlash2: %w. Check the node agent service log for DFlash2 fetch output",err)}
  var draft struct{OK bool `json:"ok"`; Pack string `json:"pack"`}
  if err:=json.Unmarshal(out.Bytes(),&draft);err!=nil{return nil,fmt.Errorf("decode Strata DFlash2 fetch result: %w. Check the node agent service log for DFlash2 fetch output",err)}
  if !draft.OK || draft.Pack==""{return nil,fmt.Errorf("explicit Strata DFlash2 did not yield its verified pack. Check the node agent service log for DFlash2 fetch output")}
  pack,err:=ownedStrataPath(draft.Pack,root);if err!=nil{return nil,fmt.Errorf("verify Strata DFlash2 pack path: %w. Check the node agent service log for DFlash2 fetch output",err)}
  cfg["draft_model"]=pack
  if m.family==strataQwen4{cfg["draft_tap"]="block-input"}
 }
 encoded,err:=json.Marshal(cfg);if err!=nil{return nil,err}
 // Do not publish completed preparation until its assets and options render.
 if _,err:=renderStrataConfig(p,cfg,root);err!=nil{return nil,setupFailure(err)}
 return encoded,nil
}
