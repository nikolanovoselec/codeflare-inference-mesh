package agent

import (
 "archive/tar"
 "bytes"
 "compress/gzip"
 "context"
 "crypto/sha256"
 "encoding/hex"
 "fmt"
 "io"
 "net/http"
 "os"
 "os/exec"
 "path"
 "path/filepath"
 "runtime"
 "strconv"
 "strings"
 "time"
)

const strataReleases = "https://github.com/Niko1221/Strata/releases/download/"

type strataPackage struct {
 version, release, name, sha256, manifest string
 size, unpacked int64
}

// Package digests and lengths are from the Ed25519-verified v0.2.29 stable
// feed (key 5d1bc23abbeffd0d). No runtime feed or package URL override.
var strataControl = strataPackage{"0.1.78","v0.2.29","strata-control-0.1.78-linux-x86_64.tar.gz","5b240a63b304ef15f5d02eb7997ff4a3a58aaa01675b412de74243d9f169eaa8","",96682154,340573075}
var strataShapeEngine = strataPackage{"0.1.77","v0.2.29","strata-q4-lite-0.1.77-linux-x86_64-cuda-cuda13.tar.gz","d158125045a892f4e403f633b00c272c32ff5de99dbc5c36f4581b9a098c7c41","56c8574b2813acf62be5f1296e6f772fd99f81742f99328176256b6a81b3ee57",717974995,1242693476}
var strataGenericEngine = strataPackage{"0.1.73","v0.2.25","strata-engine-0.1.73-linux-x86_64-cuda-cuda13.tar.gz","cb26b74a4e62b0f820e600e3dad0d30d33bb69f8de0f2ad3916f9c882cee41a2","fd6857cf7c0ae10b184691c043cf2fbc82e4474e9232fd0e5e154340b10344e3",612551028,975540386}

type strataContextReader struct { ctx context.Context; src io.Reader }
func (r strataContextReader) Read(b []byte)(int,error){if err:=r.ctx.Err();err!=nil{return 0,err};return r.src.Read(b)}

func matchesStrataDigest(ctx context.Context, file string, size int64, digest string) bool {
 st,err:=os.Lstat(file);if err!=nil || !st.Mode().IsRegular() || (size>=0 && st.Size()!=size){return false}
 f,err:=os.Open(file);if err!=nil{return false};defer f.Close()
 h:=sha256.New();_,err=io.Copy(h,strataContextReader{ctx,f});return err==nil && hex.EncodeToString(h.Sum(nil))==digest
}

func stageStrataArchive(ctx context.Context, dest string, body io.Reader, size int64, digest string) error {
 if size<=0 || size==1<<63-1 {return fmt.Errorf("invalid Strata artifact length")}
 if err:=os.MkdirAll(filepath.Dir(dest),0700);err!=nil{return err}
 f,err:=os.CreateTemp(filepath.Dir(dest),".strata-part-*");if err!=nil{return err}
 defer os.Remove(f.Name());defer f.Close()
 hash:=sha256.New()
 n,err:=io.Copy(io.MultiWriter(f,hash),io.LimitReader(strataContextReader{ctx,body},size+1));if err!=nil{return fmt.Errorf("stage Strata artifact: %w",err)}
 if n!=size || hex.EncodeToString(hash.Sum(nil))!=digest{return fmt.Errorf("Strata artifact failed length/SHA-256 verification")}
 if err:=ctx.Err();err!=nil{return err}
 if err:=f.Sync();err!=nil{return err};if err:=f.Close();err!=nil{return err}
 return os.Rename(f.Name(),dest)
}

func ensureStrataArchive(ctx context.Context,dest string,size int64,digest string,open func(context.Context)(io.ReadCloser,error)) error {
 if matchesStrataDigest(ctx,dest,size,digest){return nil};if err:=ctx.Err();err!=nil{return err}
 body,err:=open(ctx);if err!=nil{return err};defer body.Close()
 return stageStrataArchive(ctx,dest,body,size,digest)
}

func fetchStrata(ctx context.Context, rawURL string) (io.ReadCloser,error) {
 req,err:=http.NewRequestWithContext(ctx,http.MethodGet,rawURL,nil);if err!=nil{return nil,err}
 client:=&http.Client{CheckRedirect:func(r *http.Request, via []*http.Request)error{
  if len(via)>=10 || r.URL.Scheme!="https" {return fmt.Errorf("Strata download redirect refused")};return nil
 }}
 resp,err:=client.Do(req);if err!=nil{return nil,fmt.Errorf("Strata publisher request failed: %s",req.URL.Hostname())}
 if resp.StatusCode!=http.StatusOK{resp.Body.Close();return nil,fmt.Errorf("Strata publisher %s returned HTTP %d",req.URL.Hostname(),resp.StatusCode)}
 return resp.Body,nil
}

func (p strataPackage) archive(ctx context.Context,root string)(string,error){
 local:=filepath.Join(root,"downloads",p.sha256,p.name)
 err:=ensureStrataArchive(ctx,local,p.size,p.sha256,func(ctx context.Context)(io.ReadCloser,error){return fetchStrata(ctx,strataReleases+p.release+"/"+p.name)})
 if err!=nil{return "",fmt.Errorf("Strata package %s: %w",p.name,err)};return local,nil
}

// Control ships relative Python symlinks. Create them only after all regular
// files, never write through them, and reject every link that resolves outside
// the fresh private tree. Signed engine extraction belongs to Control itself.
func extractStrataControl(ctx context.Context,archive,dest string,limit int64) error {
 f,err:=os.Open(archive);if err!=nil{return err};defer f.Close()
 gz,err:=gzip.NewReader(f);if err!=nil{return err};defer gz.Close()
 tr:=tar.NewReader(strataContextReader{ctx,gz})
 links:=map[string]string{}
 for {
  h,e:=tr.Next();if e==io.EOF{break};if e!=nil{return e}
  name:=path.Clean(h.Name)
  if !filepath.IsLocal(name) || strings.ContainsAny(h.Name,"\\\x00"){return fmt.Errorf("unsafe Strata archive entry")}
  out:=filepath.Join(dest,name)
  switch h.Typeflag {
  case tar.TypeDir:
   if err:=os.MkdirAll(out,0700);err!=nil{return err}
  case tar.TypeReg:
   if name=="." || h.Size<0 || h.Size>limit{return fmt.Errorf("Strata Control expanded size exceeds pin")};limit-=h.Size
   if err:=os.MkdirAll(filepath.Dir(out),0700);err!=nil{return err}
   mode:=os.FileMode(0600);if h.Mode&0111!=0{mode=0700}
   file,err:=os.OpenFile(out,os.O_CREATE|os.O_EXCL|os.O_WRONLY,mode);if err!=nil{return err}
   _,err=io.CopyN(file,tr,h.Size);closeErr:=file.Close();if err!=nil{return err};if closeErr!=nil{return closeErr}
  case tar.TypeSymlink:
   target:=h.Linkname
   if name=="." || target=="" || path.IsAbs(target) || strings.ContainsAny(target,"\\\x00") || !filepath.IsLocal(path.Join(path.Dir(name),target)) || links[out]!=""{return fmt.Errorf("unsafe Strata archive symlink")}
   if err:=os.MkdirAll(filepath.Dir(out),0700);err!=nil{return err};links[out]=target
  default:return fmt.Errorf("unsupported Strata archive entry type %d",h.Typeflag)
  }
 }
 for name,target:=range links {if err:=os.Symlink(target,name);err!=nil{return err}}
 for name:=range links {if _,err:=ownedStrataPath(name,dest);err!=nil{return err}}
 return nil
}

func ownedStrataPath(p,root string)(string,error){
 if !filepath.IsAbs(p){return "",fmt.Errorf("Strata path is not absolute")}
 p,err:=filepath.EvalSymlinks(p);if err!=nil{return "",err}
 root,err=filepath.EvalSymlinks(root);if err!=nil{return "",err}
 rel,err:=filepath.Rel(root,p);if err!=nil || !filepath.IsLocal(rel){return "",fmt.Errorf("prepared Strata path escapes the owned directory")}
 return p,nil
}

func validateStrataPlatform(goos,goarch string,cuda bool)error{
 if goos!="linux"{return fmt.Errorf("Strata requires Linux (observed %s)",goos)}
 if goarch!="amd64"{return fmt.Errorf("Strata requires x86-64 (observed %s)",goarch)}
 if !cuda{return fmt.Errorf("Strata requires compatible NVIDIA CUDA hardware and driver")};return nil
}

func strataHardware(ctx context.Context, gpu *int) error {
 if err:=validateStrataPlatform(runtime.GOOS,runtime.GOARCH,true);err!=nil{return err}
 probe,cancel:=context.WithTimeout(ctx,10*time.Second);defer cancel()
 args:=[]string{"--query-gpu=driver_version,compute_cap","--format=csv,noheader,nounits"}
 if gpu!=nil{args=append(args,"-i",strconv.Itoa(*gpu))}
 out,err:=exec.CommandContext(probe,"nvidia-smi",args...).Output();if err!=nil{return validateStrataPlatform(runtime.GOOS,runtime.GOARCH,false)}
 // The pin's signed feed lists native sm_75/86/89/120 and compute_120 PTX.
 // Reject mixed unsupported devices without explicit GPU selection: setup
 // can otherwise choose a different device from the one that passed probing.
 rows:=strings.Split(strings.TrimSpace(string(out)),"\n")
 for _,row:=range rows {
  driver,cc,_:=strings.Cut(row,",");bits:=strings.Split(strings.TrimSpace(driver),".")
  if len(bits)<2{return fmt.Errorf("Strata requires NVIDIA driver 580.65 or newer")}
  major,_:=strconv.Atoi(bits[0]);minor,_:=strconv.Atoi(bits[1]);
  if major<580 || (major==580 && minor<65){return fmt.Errorf("Strata requires NVIDIA driver 580.65 or newer")}
  if !oneOf(strings.TrimSpace(cc),"7.5","8.6","8.9","12.0"){return fmt.Errorf("Strata CUDA13 pin does not include NVIDIA compute capability %s",strings.TrimSpace(cc))}
 }
 return nil
}

func strataEnv(root,install,components string) []string {
 return []string{"PATH="+os.Getenv("PATH"),"LANG=C.UTF-8","HOME="+install,
  "XDG_CONFIG_HOME="+filepath.Join(install,"xdg-config"),"XDG_CACHE_HOME="+filepath.Join(root,"cache"),"XDG_DATA_HOME="+filepath.Join(install,"xdg-data"),
  "XDG_STATE_HOME="+filepath.Join(install,"xdg-state"),"HF_HOME="+filepath.Join(root,"cache","hub"),
  "STRATA_CONTROL_INSTALL=1","STRATA_NEED_ENGINE=1","STRATA_INSTALL_DIR="+install,"STRATA_COMPONENTS_DIR="+components,
  "STRATA_PROFILE_DIR="+filepath.Join(install,"profiles"),"PYTHONNOUSERSITE=1","PYTHONDONTWRITEBYTECODE=1","STRATA_REQUIRE_SIGNED_COMPONENTS=1"}
}

// Verify the installed Control tree against the verified archive, including
// importable Python modules and bundled libraries, not just entry points.
func verifyInstalledStrataControl(ctx context.Context,archive,dir string) bool {
 if !validStrataControl(dir){return false}
 f,err:=os.Open(archive);if err!=nil{return false};defer f.Close()
 z,err:=gzip.NewReader(f);if err!=nil{return false};defer z.Close()
 tr:=tar.NewReader(strataContextReader{ctx,z})
 expected:=map[string]bool{".":true}
 for {
  h,err:=tr.Next();if err==io.EOF{break};if err!=nil{return false}
  name:=path.Clean(h.Name)
  if !filepath.IsLocal(name) || strings.Contains(h.Name,"\\"){return false}
  for parent:=name;!expected[parent];parent=path.Dir(parent){expected[parent]=true}
  file:=filepath.Join(dir,name)
  st,err:=os.Lstat(file);if err!=nil{return false}
  switch h.Typeflag {
  case tar.TypeDir:if !st.IsDir(){return false}
  case tar.TypeSymlink:
   actual,err:=os.Readlink(file);if err!=nil || actual!=h.Linkname{return false}
   if _,err:=ownedStrataPath(file,dir);err!=nil{return false}
  case tar.TypeReg:
   if !st.Mode().IsRegular() || st.Size()!=h.Size || (st.Mode()&0100!=0)!=(h.Mode&0111!=0){return false}
   source,err:=os.Open(file);if err!=nil{return false}
   want,got:=sha256.New(),sha256.New()
   _,archiveErr:=io.Copy(want,tr)
   _,fileErr:=io.Copy(got,strataContextReader{ctx,source});_ = source.Close()
   if archiveErr!=nil || fileErr!=nil || !bytes.Equal(want.Sum(nil),got.Sum(nil)){return false}
  default:return false
  }
 }
 err=filepath.WalkDir(dir,func(name string,entry os.DirEntry,err error)error{
  if err!=nil{return err};rel,err:=filepath.Rel(dir,name);if err!=nil{return err}
  if !expected[filepath.ToSlash(rel)] {return fmt.Errorf("unexpected Strata Control cache entry")};return nil
 })
 return err==nil
}
