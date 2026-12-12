package agent

import (
 "encoding/json"
 "fmt"
 "io"
 "os"
 "path/filepath"
 "strconv"
 "strings"
)

func readStrataConfig(file string)(map[string]any,error){
 f,err:=os.Open(file);if err!=nil{return nil,err};defer f.Close()
 var cfg map[string]any
 err=json.NewDecoder(io.LimitReader(f,1<<20)).Decode(&cfg)
 return cfg,err
}

func renderStrataProfile(p ModelProfile,prepared,root string)([]byte,error){
 file,err:=ownedStrataPath(prepared,root);if err!=nil{return nil,err}
 cfg,err:=readStrataConfig(file);if err!=nil{return nil,err}
 return renderStrataConfig(p,cfg,root)
}

func renderStrataConfig(p ModelProfile, prepared map[string]any, root string)([]byte,error){
 m,err:=validateStrataProfile(p);if err!=nil{return nil,err};s:=p.Strata
 exe:="component:strata-q4-lite"
 if m.pack{exe+="/strata-q4-lite"}else if m.family=="qwen"{exe="component:strata-engine"}
 if got:=prepared["exe"];got!=exe && !(m.family==strataQwen4 && !m.pack && got==exe+"/strata") {return nil,fmt.Errorf("Strata setup selected an unexpected engine component")}

 // Native setup is a verified program under private HOME/XDG directories.
 // Carry its model data and engine plan, not old hooks, auth, arbitrary env,
 // serving features or network settings. Router fields are rendered below.
 cfg:=make(map[string]any)
 for _,k:=range []string{"exe","arch","backend","qwen4_mtp_mode","qwen4_mtp_spec","loop_direct_t1","qwen4_loop_direct_t1","reasoning_effort","thinking","draft_vocab","mtp","gpu","gpus_asked","parallel","context","saved_tuning","rope_scaling","rope_scale"}{
  if v,ok:=prepared[k];ok{cfg[k]=v}
 }
 for _,k:=range []string{"cwd","tokenizer","draft_model","qwen4_mtp","qwen4_loop"}{
  if v,ok:=prepared[k];ok {
   name,ok:=v.(string);if !ok{return nil,fmt.Errorf("invalid prepared Strata %s",k)}
   owned,err:=ownedStrataPath(name,root);if err!=nil{return nil,fmt.Errorf("prepared Strata %s: %w",k,err)};cfg[k]=owned
  }else if oneOf(k,"cwd","tokenizer"){return nil,fmt.Errorf("prepared Strata %s is missing",k)}
 }
 if lib,ok:=prepared["lib_dirs"].([]any);ok {
  var dirs []string
  for _,v:=range lib {
   path,ok:=v.(string);if !ok{return nil,fmt.Errorf("invalid Strata library directory")}
   if _,err:=ownedStrataPath(path,root);err==nil{dirs=append(dirs,path)}
  }
  cfg["lib_dirs"]=dirs // the signed engine supplies CUDA userspace
 }
 if env,ok:=prepared["env"].(map[string]any);ok && env["STRATA_SPEC_COST"]=="1"{cfg["env"]=map[string]string{"STRATA_SPEC_COST":"1"}}
 if tap,ok:=prepared["draft_tap"].(string);ok && oneOf(tap,"block-input","post-layer") {cfg["draft_tap"]=tap}

 raw,ok:=prepared["args"].([]any);if !ok || len(raw)==0{return nil,fmt.Errorf("Strata setup did not supply an engine plan")}
 args:=make([]string,0,len(raw))
 for _,x:=range raw{v,ok:=x.(string);if !ok || strings.ContainsRune(v,0){return nil,fmt.Errorf("invalid Strata setup engine argument")};args=append(args,v)}
 for i,arg:=range args {
  if filepath.IsAbs(arg) {
   if _,err:=ownedStrataPath(arg,root);err!=nil {
    // Trusted setup may plan output files (e.g. learned expert profiles)
    // that don't yet exist. Require the containing directory to be owned.
    if i==0 || !oneOf(args[i-1],"--expert-profile-save","--log") {return nil,fmt.Errorf("Strata prepared artifact for %q: %w",arg,err)}
    if _,err:=ownedStrataPath(filepath.Dir(arg),root);err!=nil{return nil,err}
   }
  }
 }
 // Drop server/remote modes that the existing agent never dispatches.
 args=strataDropFlags(args,"--host","--port","--api-key","--peer-device","--layer-split","--device-list","--rpc")
 if m.pack{args=strataDropFlags(args,"--kv-resident","--ple-io","--expert-cache","--conversation-cache-mib","--conversation-cache-min-free-mib","--vram-reserve-mib","--prefill")}
 contextFlag,reserveFlag,prefillFlag:="--max-context","--vram-reserve-mib","--prefill"
 if m.pack{contextFlag,reserveFlag,prefillFlag="--max-ctx","--vram-reserve","--chunk"}
 if n:=strataContext(p);n>0{args=strataSetFlag(strataDropFlags(args,"--max-context","--max-ctx"),contextFlag,strconv.Itoa(n))}
 if s.Parallel>0 {
  args=strataDropFlags(args,"--parallel","--batch","--slots")
  // The GGUF engine is single slot; don't turn the batch path on to set it.
  cfg["parallel"]=s.Parallel
  if m.pack && s.Parallel>1{args=strataSetFlag(args,"--parallel",strconv.Itoa(s.Parallel))}
 }
 if n:=s.KV;!oneOf(n,"","auto"){args=strataSetFlag(args,"--kv",n)}
 if n:=s.PLEIO;!oneOf(n,"","auto"){args=strataSetFlag(args,"--ple-io",n)}
 if n:=s.ExpertCache;n!=nil && (!m.pack && m.family!="qwen"){args=strataSetFlag(args,"--expert-cache",string(*n))}
 for _,opt:=range []struct{flag string;n *int}{{reserveFlag,s.VramReserveMib},{prefillFlag,s.Prefill},{"--conversation-cache-mib",s.ConversationCacheMib},{"--conversation-cache-min-free-mib",s.ConversationCacheMinFreeMib}}{
  if opt.n!=nil{args=strataSetFlag(args,opt.flag,strconv.Itoa(*opt.n))}
 }
 if s.KVStreaming!=nil && !*s.KVStreaming {
  args=strataDropFlags(args,"--kv-resident")
 }else if s.KVResident!=nil{args=strataSetFlag(args,"--kv-resident",strconv.Itoa(*s.KVResident))}
 if s.GPU!=nil{cfg["gpu"]=*s.GPU;cfg["gpus_asked"]=true;args=strataDropFlags(args,"--gpu","--device")}
 if s.MaxQueue!=nil{cfg["max_queue"]=*s.MaxQueue}
 if s.QueueTimeoutSeconds!=nil{cfg["queue_timeout"]=*s.QueueTimeoutSeconds}
 if !oneOf(s.Effort,"","auto"){cfg["reasoning_effort"]=s.Effort;delete(cfg,"thinking")}
 if s.Loop!=nil {
  if *s.Loop && cfg["qwen4_loop"]==nil{return nil,fmt.Errorf("explicit Strata Loop was not prepared")}
  if !*s.Loop{delete(cfg,"qwen4_loop");delete(cfg,"qwen4_loop_direct_t1");args=strataDropFlags(args,"--loop-adapter","--loop-passes","--loop-coda","--loop","--loop-file","--loop-direct-t1")}
 }
 drafting:=s.Drafting
 if drafting==""{drafting="auto"}
 cfg["drafting"]=drafting
 switch drafting {
 case "off":
  for _,k:=range []string{"qwen4_mtp","qwen4_mtp_mode","qwen4_mtp_spec","draft_model","draft_tap"}{delete(cfg,k)}
  cfg["mtp"]=false
  args=strataDropFlags(args,"--mtp","--mtp-auto","--draft-model","--draft-tap")
 case "mtp":
  if cfg["qwen4_mtp"]==nil && strataFlagValue(args,"--mtp")==""{return nil,fmt.Errorf("explicit Strata MTP was not prepared")}
  if mtp, ok := cfg["qwen4_mtp"].(string); ok {
   info, err := os.Stat(mtp)
   if err != nil {return nil, err}
   if info.IsDir() {
    dense, err := ownedStrataPath(filepath.Join(mtp,"dense.bin"),root)
    if err != nil {return nil,fmt.Errorf("prepared Strata MTP is missing dense.bin: %w",err)}
    info,err=os.Stat(dense)
    if err!=nil{return nil,err}
   }
   if !info.Mode().IsRegular() || info.Size()==0 {return nil, fmt.Errorf("prepared Strata MTP payload is not a nonempty file")}
  }
  cfg["qwen4_mtp_mode"]="on";delete(cfg,"mtp")
 case "dflash2":
  if cfg["draft_model"]==nil || (m.family==strataQwen4 && cfg["draft_tap"]!="block-input"){return nil,fmt.Errorf("explicit Strata DFlash2 requires its verified drafter and tap")}
  if m.family==strataQwen4{args=strataSetFlag(args,"--draft-model",cfg["draft_model"].(string))}
  delete(cfg,"mtp")
 }
 if s.Vision=="off"{
  args=strataDropFlags(args,"--vision","--vision-device","--vision-max-pixels")
 }else if m.pack {
  if s.VisionTokens!=nil{return nil,fmt.Errorf("native Strata vision does not take a token limit")}
  if oneOf(s.Vision,"cpu","gpu"){
   if strataFlagValue(args,"--vision")==""{return nil,fmt.Errorf("explicit native Strata vision was not prepared")}
   args=strataSetFlag(args,"--vision-device",s.Vision)
  }
 }else if vision,ok:=prepared["vision"].(map[string]any);ok {
  rendered:=map[string]any{}
  for _,k:=range []string{"exe","mmproj","model"}{
   val,ok:=vision[k].(string);if !ok{return nil,fmt.Errorf("invalid Strata image reader %s",k)}
   if k=="exe" && oneOf(val,"component:strata-engine/strata-vision","component:strata-q4-lite/strata-vision"){rendered[k]=val;continue}
   owned,err:=ownedStrataPath(val,root);if err!=nil{return nil,err};rendered[k]=owned
  }
  for _,k:=range []string{"gpu","max_tokens","threads"}{if v,ok:=vision[k];ok{rendered[k]=v}}
  if oneOf(s.Vision,"cpu","gpu"){rendered["gpu"]=s.Vision=="gpu"}
  if s.VisionTokens!=nil{rendered["max_tokens"]=*s.VisionTokens}
  cfg["vision"]=rendered
 }else if oneOf(s.Vision,"cpu","gpu") || s.VisionTokens!=nil {return nil,fmt.Errorf("explicit Strata vision reader was not prepared")}
 // Mark profile-specified values as explicit to Control's automatic fit pass.
 var explicit []string
 for _, opt:=range []struct{flag string; set bool}{
  {contextFlag,strataContext(p)>0}, {reserveFlag,s.VramReserveMib!=nil}, {prefillFlag,s.Prefill!=nil},
  {"--kv",!oneOf(s.KV,"","auto")}, {"--kv-resident",s.KVResident!=nil && (s.KVStreaming==nil || *s.KVStreaming)},
  {"--ple-io",!oneOf(s.PLEIO,"","auto")},{"--expert-cache",s.ExpertCache!=nil},
  {"--conversation-cache-mib",s.ConversationCacheMib!=nil},{"--conversation-cache-min-free-mib",s.ConversationCacheMinFreeMib!=nil},
 } {
  if value:=strataFlagValue(args,opt.flag); opt.set && value!="" {explicit=append(explicit,opt.flag,value)}
 }
 if len(explicit)>0 {cfg["user_args"]=explicit}
 cfg["model_name"]=p.UpstreamModel
 cfg["args"]=args
 cfg["host"]="127.0.0.1"
 cfg["open_browser"]=false
 return json.Marshal(cfg)
}

func strataFlagValue(args []string,name string)string{
 for i:=len(args)-2;i>=0;i--{if args[i]==name && !strings.HasPrefix(args[i+1],"--"){return args[i+1]}};return ""
}

func strataDropFlags(args []string,flags ...string)[]string{
 out:=make([]string,0,len(args))
 for i:=0;i<len(args);i++ {
  name,_,joined:=strings.Cut(args[i],"=")
  if oneOf(name,flags...){if !joined && i+1<len(args) && !strings.HasPrefix(args[i+1],"--"){i++};continue}
  out=append(out,args[i])
 }
 return out
}

func strataSetFlag(args []string,name,value string)[]string{
 return append(strataDropFlags(args,name),name,value)
}
