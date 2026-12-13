package agent

import (
 "context"
 "crypto/sha256"
 "encoding/json"
 "fmt"
 "io"
 "net/url"
 "os"
 "path"
 "path/filepath"
 "regexp"
 "strings"
)

var strataCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var strataDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var strataQuantSeparator = regexp.MustCompile(`[^A-Z0-9_]+`)

type strataHubFile struct {
 Path string
 Size int64
 SHA256 string
}

type strataHubPlan struct {
 Revision string
 Files map[string]strataHubFile
}

func resolveStrataHubArtifacts(metadata io.Reader, profile ModelProfile)(strataHubPlan,error){
 m,err:=validateStrataProfile(profile)
 if err!=nil{return strataHubPlan{},err};if m.repo==""{return strataHubPlan{},fmt.Errorf("Strata Hub plan requires a custom model")}
 var info struct {
  SHA string `json:"sha"`
  Siblings []struct {
   Name string `json:"rfilename"`
   Size int64 `json:"size"`
   LFS struct { SHA string `json:"sha256"` } `json:"lfs"`
  } `json:"siblings"`
 }
 if err:=json.NewDecoder(io.LimitReader(metadata,16<<20)).Decode(&info);err!=nil{return strataHubPlan{},fmt.Errorf("decode Strata Hub metadata: %w",err)}
 s:=profile.Strata
 if !strataCommit.MatchString(info.SHA) || (s.ResolvedRevision!="" && info.SHA!=s.ResolvedRevision) || (strataCommit.MatchString(s.Revision) && info.SHA!=s.Revision){return strataHubPlan{},fmt.Errorf("Strata Hub did not resolve the requested immutable revision")}
 names:=make(map[string]strataHubFile,len(info.Siblings))
 for _,f:=range info.Siblings {
  if !safeStrataGGUF(f.Name) {continue}
  if _,ok:=names[f.Name];ok{return strataHubPlan{},fmt.Errorf("duplicate Strata Hub file metadata")}
  names[f.Name]=strataHubFile{f.Name,f.Size,f.LFS.SHA}
 }
 quant:=strings.TrimPrefix(m.build,"UD-")
 if strings.HasPrefix(m.build,"GSQ-RCO-"){quant=strings.TrimPrefix(m.build,"GSQ-RCO-")}
 validPair:=func(one,two string)bool{
  const first, second = "-00001-of-00002.gguf","-00002-of-00002.gguf"
  if !strings.HasSuffix(strings.ToLower(one),first) || len(two)<=len(second) || !strings.HasSuffix(strings.ToLower(two),second) || one[:len(one)-len(first)]!=two[:len(two)-len(second)]{return false}
  if strings.HasPrefix(m.build,"GSQ-RCO-") && !strings.Contains(strings.ToUpper(one),"GSQ-RCO") {return false}
  if !strings.HasPrefix(m.build,"GSQ-RCO-") && strings.Contains(strings.ToUpper(one),"GSQ-RCO") {return false}
  return oneOf(quant,strataQuantSeparator.Split(strings.ToUpper(one),-1)...)
 }
 one,two:=s.Shard1,s.Shard2
 if one=="" {
  for n:=range names {
   const shardSuffix="-00001-of-00002.gguf"
   if !strings.HasSuffix(strings.ToLower(n),shardSuffix){continue}
   sibling:=n[:len(n)-len(shardSuffix)]+"-00002-of-00002"+path.Ext(n)
   if _,ok:=names[sibling];ok && validPair(n,sibling){
    if one!="" {return strataHubPlan{},fmt.Errorf("ambiguous Strata Hub shard pair for %s; specify both names",quant)};one,two=n,sibling
   }
  }
 }
 if !validPair(one,two){return strataHubPlan{},fmt.Errorf("Strata Hub requires an exact split GGUF pair for %s",quant)}
 files:=map[string]strataHubFile{}
 add:=func(role,n string)error{
  f,ok:=names[n];if !ok || f.Size<=0 || !strataDigest.MatchString(f.SHA256){return fmt.Errorf("Strata Hub %s missing or without a publisher length and SHA-256",role)}
  for _,used:=range files{if used.Path==n{return fmt.Errorf("Strata Hub artifact roles must use distinct files")}}
  files[role]=f;return nil
 }
 if err:=add("shard1",one);err!=nil{return strataHubPlan{},err};if err:=add("shard2",two);err!=nil{return strataHubPlan{},err}
 const textOnly = "For text only, set Vision reader to Off and clear Vision projector GGUF and Max image tokens if set."
 companion:=func(role,explicit,prefix string,allowed bool)error{
  cpuProjector:=role=="projector" && s.Vision=="cpu"
  selectFile:=func(name string)error{
   err:=add(role,name)
   if err!=nil && cpuProjector{return fmt.Errorf("CPU vision cannot use Vision projector GGUF %q: %w. Set it to the exact path of a compatible projector in the pinned revision. %s",name,err,textOnly)}
   return err
  }
  if explicit!=""{return selectFile(explicit)}
  if !allowed{return nil}
  // Keep the first two paths in lexical order for deterministic, bounded help.
  var name, second string
  for n:=range names{
   if !strings.Contains(strings.ToLower(path.Base(n)),prefix) || n==one || n==two{continue}
   if name=="" || n<name{name,second=n,name}else if second=="" || n<second{second=n}
  }
  if cpuProjector{
   if second!=""{return fmt.Errorf("CPU vision found multiple projectors in the pinned revision. Set Vision projector GGUF to the exact repository-relative path, for example %q or %q. %s",name,second,textOnly)}
   if name==""{return fmt.Errorf("CPU vision found no projector in the pinned revision. Set Vision projector GGUF to the exact path of a compatible projector in that revision, if present. %s",textOnly)}
  }
  if name!="" && second==""{return selectFile(name)};return nil
 }
 if err:=companion("projector",s.Projector,"mmproj",s.Vision!="off");err!=nil{return strataHubPlan{},err}
 // With explicit MTP, the selected build may instead carry its draft layer in
 // shard 1; the preparation lane must prove it before offering that mode.
 if err:=companion("mtpFile",s.MTPFile,"mtp",oneOf(s.Drafting,"auto","mtp"));err!=nil{return strataHubPlan{},err}
 return strataHubPlan{info.SHA,files},nil
}

func strataIdentity(value any) string {
 encoded,_:=json.Marshal(value)
 return fmt.Sprintf("%x",sha256.Sum256(encoded))
}

func loadStrataHubPlan(ctx context.Context,root string,m strataModel,p ModelProfile)(strataHubPlan,error){
 ref:=p.Strata.ResolvedRevision
 if !strataCommit.MatchString(ref){return strataHubPlan{},fmt.Errorf("Strata custom source is missing its assigned Hub commit")}
 // Nodes verify the same immutable assignment; never resolve a mutable label locally.
 key:=strataIdentity([2]string{m.repo,ref})
 local:=filepath.Join(root,"hub-refs",key+".json")
 if b,err:=os.ReadFile(local);err==nil {
  if plan,err:=resolveStrataHubArtifacts(strings.NewReader(string(b)),p);err==nil{return plan,nil}
 }
 reqCtx,cancel:=context.WithTimeout(ctx,strataMetadataTimeout);defer cancel()
 response,err:=fetchStrata(reqCtx,"https://huggingface.co/api/models/"+m.repo+"/revision/"+url.PathEscape(ref)+"?blobs=true");if err!=nil{return strataHubPlan{},err};defer response.Close()
 const limit=16<<20
 b,err:=io.ReadAll(io.LimitReader(response,limit+1));if err!=nil{return strataHubPlan{},err};if len(b)>limit{return strataHubPlan{},fmt.Errorf("Strata Hub metadata exceeds limit")}
 plan,err:=resolveStrataHubArtifacts(strings.NewReader(string(b)),p);if err!=nil{return plan,err}
 if err:=writeStrataPrivateFile(local,b);err!=nil{return strataHubPlan{},err};return plan,nil
}

func fetchStrataHubFile(ctx context.Context,root,repo,revision string,file strataHubFile)(string,error){
 // Content-address across models and revisions, including shared companions.
 local:=filepath.Join(root,"hub-objects",file.SHA256+".gguf")
 segments:=strings.Split(file.Path,"/");for i:=range segments{segments[i]=url.PathEscape(segments[i])}
 err:=ensureStrataArchive(ctx,local,file.Size,file.SHA256,func(ctx context.Context)(io.ReadCloser,error){return fetchStrata(ctx,"https://huggingface.co/"+repo+"/resolve/"+revision+"/"+strings.Join(segments,"/"))})
 if err!=nil{return "",fmt.Errorf("Strata Hub artifact %s: %w",file.Path,err)};return local,nil
}

func writeStrataPrivateFile(name string,data []byte)error{
 dir:=filepath.Dir(name);if err:=os.MkdirAll(dir,0700);err!=nil{return err}
 f,err:=os.CreateTemp(dir,".strata-write-*");if err!=nil{return err};defer os.Remove(f.Name());defer f.Close()
 if _,err=f.Write(data);err!=nil{return err};if err=f.Close();err!=nil{return err};return os.Rename(f.Name(),name)
}
