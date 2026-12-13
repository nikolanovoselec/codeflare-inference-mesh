package agent

import (
 "encoding/json"
 "fmt"
 "path"
 "regexp"
 "strconv"
 "strings"
)

// StrataSettings is the resolved profile wire contract. Pointers distinguish
// omitted settings from intentionally zero or false overrides.
type StrataSettings struct {
 ModelRef string `json:"modelRef"`
 BindPort int `json:"bindPort,omitempty"`
 ContextWindow int `json:"contextWindow,omitempty"`
 Parallel int `json:"parallel,omitempty"`
 KV string `json:"kv,omitempty"`
 KVStreaming *bool `json:"kvStreaming,omitempty"`
 KVResident *int `json:"kvResident,omitempty"`
 VramReserveMib *int `json:"vramReserveMib,omitempty"`
 ExpertCache *StrataExpertCache `json:"expertCache,omitempty"`
 PLEIO string `json:"pleIO,omitempty"`
 Prefill *int `json:"prefill,omitempty"`
 ExperimentalJointPrefill bool `json:"experimentalJointPrefill,omitempty"`
 ConversationCacheMib *int `json:"conversationCacheMib,omitempty"`
 ConversationCacheMinFreeMib *int `json:"conversationCacheMinFreeMib,omitempty"`
 Drafting string `json:"drafting,omitempty"`
 Vision string `json:"vision,omitempty"`
 Effort string `json:"effort,omitempty"`
 MaxQueue *int `json:"maxQueue,omitempty"`
 QueueTimeoutSeconds *float64 `json:"queueTimeoutSeconds,omitempty"`
 VisionTokens *int `json:"visionTokens,omitempty"`
 GPU *int `json:"gpu,omitempty"`
 Loop *bool `json:"loop,omitempty"`
 Revision string `json:"revision,omitempty"`
 ResolvedRevision string `json:"resolvedRevision,omitempty"`
 Shard1 string `json:"shard1,omitempty"`
 Shard2 string `json:"shard2,omitempty"`
 Projector string `json:"projector,omitempty"`
 MTPFile string `json:"mtpFile,omitempty"`
}

// StrataExpertCache allows exactly the engine's auto word or an integer.
type StrataExpertCache string

func (s *StrataExpertCache) UnmarshalJSON(b []byte) error {
 if string(b) == `"auto"` { *s = "auto"; return nil }
 n, err := strconv.Atoi(string(b)); if err != nil || n < 0 { return fmt.Errorf("strata expertCache must be auto or a nonnegative integer") }
 *s = StrataExpertCache(strconv.Itoa(n)); return nil
}

func (s StrataExpertCache) MarshalJSON() ([]byte, error) {
 if s == "auto" { return json.Marshal(string(s)) }
 if n, err := strconv.Atoi(string(s)); err == nil && n >= 0 { return json.Marshal(n) }
 return nil, fmt.Errorf("invalid strata expertCache")
}

type strataModel struct { family, build, repo string; pack bool }

const strataQwen4 = "qwen4-35b-a3b"
const strataMinContext = 262144

var strataName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]+)*$`)
var strataPathPart = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_. -]{0,254}$`)
var strataRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(?:[./][A-Za-z0-9_-]+)*$`)

func oneOf(s string, values ...string) bool {
 for _, v := range values { if s == v { return true } }; return false
}

func parseStrataModel(ref string) (strataModel, error) {
 name, build, ok := strings.Cut(ref, ":")
 if ok {
  switch name {
  case "qwen":
   if oneOf(build,"Q2_0","IQ2_XS","IQ3_XXS","IQ3_S") { return strataModel{family:name, build:build},nil }
  case strataQwen4:
   if oneOf(build,"Compact","Balanced","Ultra") { return strataModel{family:name,build:build,pack:true},nil }
   if strataQwen4GGUF(build) { return strataModel{family:name,build:build},nil }
  default:
   owner, repo, found := strings.Cut(name,"/")
   setupBuild := build
   if !strataQwen4GGUF(setupBuild) { setupBuild = "UD-"+build }
   if found && len(owner)<=96 && len(repo)<=96 && strataName.MatchString(owner) && strataName.MatchString(repo) && strataQwen4GGUF(setupBuild) {
    return strataModel{family:strataQwen4,build:setupBuild,repo:name},nil
   }
  }
 }
 return strataModel{},fmt.Errorf("unsupported Strata model ref")
}

func strataQwen4GGUF(s string) bool {
 return oneOf(s,"UD-Q4_K_XL","UD-IQ4_XS","UD-IQ3_XXS","UD-Q5_K_XL","UD-Q6_K_XL","UD-Q8_K_XL","GSQ-RCO-IQ2_S","GSQ-RCO-IQ3_XXS","GSQ-RCO-IQ3_S")
}

func safeStrataGGUF(s string) bool {
 if len(s)>512 || !strings.EqualFold(path.Ext(s),".gguf") || path.Clean(s)!=s { return false }
 for _, p := range strings.Split(s,"/") { if p=="." || p==".." || !strataPathPart.MatchString(p) { return false } }
 return true
}

func strataContext(profile ModelProfile) int {
 if profile.Strata != nil && profile.Strata.ContextWindow != 0 { return profile.Strata.ContextWindow }
 return profile.ContextWindow
}

func validateStrataProfile(p ModelProfile) (strataModel, error) {
 s := p.Strata
 if p.Runtime!="strata" || p.SourceMode!="strata-native" || s==nil || p.UpstreamModel!=s.ModelRef || p.MeshLLM.Split {
  return strataModel{},fmt.Errorf("Strata requires a direct strata-native profile with matching model identity")
 }
 m,err:=parseStrataModel(s.ModelRef); if err!=nil { return m,err }
 invalid:=func(field string)(strataModel,error){return m,fmt.Errorf("unsupported Strata %s for %s",field,m.build)}
 if s.BindPort<0 || s.BindPort>65535 || (s.BindPort>0 && s.BindPort<1024) {return invalid("bindPort")}
 ctx:=strataContext(p)
 if (ctx != 0 && ctx < strataMinContext) || ctx > 1048576 || (m.family == "qwen" && ctx > 262144) { return invalid("contextWindow") }
 if p.ContextWindow>0 && s.ContextWindow>0 && p.ContextWindow!=s.ContextWindow {return invalid("contextWindow mismatch")}
 if s.Parallel<0 || s.Parallel>16 || (!m.pack && s.Parallel>1) || (m.family=="qwen" && s.Parallel!=0) {return invalid("parallel")}
 if !oneOf(s.KV,"","auto","fp16","int8","fp8","k8v4","q4_0") {return invalid("kv")}
 if s.ExperimentalJointPrefill && (!m.pack || m.build!="Compact" || s.Parallel!=4 || s.KV!="int8") {return invalid("experimentalJointPrefill")}
 if !oneOf(s.Drafting,"","auto","off","mtp","dflash2") {return invalid("drafting")}
 if !oneOf(s.Vision,"","auto","off","cpu","gpu") || (m.family==strataQwen4 && !m.pack && s.Vision=="gpu") {return invalid("vision")}
 if !oneOf(s.Effort,"","auto","off","low","high","xhigh") || (m.family=="qwen" && !oneOf(s.Effort,"","auto")) {return invalid("effort")}
 if !oneOf(s.PLEIO,"","auto","ram","mmap") {return invalid("pleIO")}
 if (m.family!="qwen4-35b-a3b" || m.pack) && (s.KVStreaming!=nil || s.KVResident!=nil || (s.ExpertCache!=nil && *s.ExpertCache!="auto") || !oneOf(s.PLEIO,"","auto") || s.ConversationCacheMib!=nil || s.ConversationCacheMinFreeMib!=nil) {return invalid("GGUF host tuning")}
 if s.KVStreaming!=nil && *s.KVStreaming && s.KVResident==nil {return invalid("KV streaming without residency") }
 if m.family=="qwen" && (s.KV=="fp8" || s.Prefill!=nil || s.VramReserveMib!=nil || !oneOf(s.Drafting,"","auto") || s.Loop!=nil) {return invalid("Qwen3.8 tuning")}
 if s.VisionTokens!=nil && (m.pack || s.Vision=="off" || *s.VisionTokens==0) {return invalid("visionTokens")}
 if s.Prefill!=nil && *s.Prefill==0 {return invalid("prefill")}
 for field,n:=range map[string]*int{"kvResident":s.KVResident,"vramReserveMib":s.VramReserveMib,"prefill":s.Prefill,"conversationCacheMib":s.ConversationCacheMib,"conversationCacheMinFreeMib":s.ConversationCacheMinFreeMib,"maxQueue":s.MaxQueue,"visionTokens":s.VisionTokens,"gpu":s.GPU} { if n!=nil && *n<0 {return invalid(field)} }
 if s.MaxQueue!=nil && *s.MaxQueue>4096 {return invalid("maxQueue")}
 if n:=s.QueueTimeoutSeconds;n!=nil && (s.MaxQueue==nil || *n<0.1 || *n>600) {return invalid("queueTimeoutSeconds")}
 if s.Loop!=nil && *s.Loop && (!m.pack && m.build!="UD-Q4_K_XL" || m.repo!="" || oneOf(s.Drafting,"mtp","dflash2") || s.Parallel>1) {return invalid("loop")}
 if m.repo=="" && (s.Revision!="" || s.ResolvedRevision!="" || s.Shard1!="" || s.Shard2!="" || s.Projector!="" || s.MTPFile!="") {return invalid("custom artifacts on a catalog model")}
 if s.Revision!="" && (len(s.Revision)>128 || !strataRef.MatchString(s.Revision)) {return invalid("revision")}
 if s.ResolvedRevision!="" && !strataCommit.MatchString(s.ResolvedRevision) {return invalid("resolved revision")}
 if (s.Shard1=="")!=(s.Shard2=="") {return invalid("explicit shard pair")}
 for _,n:=range []string{s.Shard1,s.Shard2,s.Projector,s.MTPFile} {if n!="" && !safeStrataGGUF(n) {return invalid("artifact path")}}
 return m,nil
}
