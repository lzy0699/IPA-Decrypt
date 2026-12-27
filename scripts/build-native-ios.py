#!/usr/bin/env python3
"""Rebuild iOS device/simulator libraries from the same locked source snapshots as Mac."""
import argparse,os,shutil,subprocess,sys,tarfile
from pathlib import Path
ROOT=Path(__file__).resolve().parents[1]
BASE=ROOT/'apps/ios';SOURCE=ROOT/'apps/macos/ThirdPartySource'
def run(*args,**kw):
 cmd=[str(x) for x in args]
 print('::notice::RUN '+' '.join(cmd),flush=True)
 p=subprocess.Popen(cmd,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,**kw)
 tail=[];errs=[]
 for line in p.stdout:
  sys.stdout.write(line);tail.append(line.rstrip());tail=tail[-40:]
  if 'error:' in line or 'FAILED:' in line: errs.append(line.rstrip());errs=errs[-25:]
 if p.wait():
  msg='FAILED '+' '.join(cmd)+' :: '+' | '.join(errs+tail[-10:])
  print('::error::'+msg.replace('%','%25').replace('\r','%0D').replace('\n','%0A')[:6000],flush=True)
  raise SystemExit(p.returncode)
def main():
 p=argparse.ArgumentParser(description=__doc__);p.add_argument('--work',type=Path,required=True);p.add_argument('--engine',choices=['tci','native'],default='tci');a=p.parse_args();w=a.work.resolve();w.mkdir(parents=True,exist_ok=True)
 run(sys.executable,ROOT/'scripts/verify-dependencies.py')
 mb=w/'mbedtls-3.6.5'
 if not mb.exists():
  with tarfile.open(SOURCE/'mbedtls-3.6.5.tar.bz2') as t:t.extractall(w,filter='data')
 jsonconfig=w/'json-package';jsonconfig.mkdir(exist_ok=True)
 (jsonconfig/'nlohmann_jsonConfig.cmake').write_text('add_library(nlohmann_json::nlohmann_json INTERFACE IMPORTED)\nset_target_properties(nlohmann_json::nlohmann_json PROPERTIES INTERFACE_INCLUDE_DIRECTORIES "'+str(SOURCE/'nlohmann_json/single_include')+'")\n')
 (jsonconfig/'nlohmann_jsonConfigVersion.cmake').write_text('set(PACKAGE_VERSION "3.12.0")\nset(PACKAGE_VERSION_COMPATIBLE TRUE)\n')
 go=w/'ipatool'
 if go.exists():raise SystemExit('Use a fresh work directory; never mutate a previous Go source copy')
 shutil.copytree(SOURCE/'ipatool',go,ignore=shutil.ignore_patterns('.git','*.a','__pycache__'))
 shutil.copyfile(BASE/'Tools/ipatool/main.go',go/'ipalabbridge/main.go')
 shutil.copyfile(BASE/'Tools/ipatool/dynamic_code_support.h',go/'ipalabbridge/dynamic_code_support.h')
 for test in (BASE/'Tools/ipatool/tests').glob('*_test.go'):
  shutil.copyfile(test,go/'ipalabbridge'/test.name)
 # purchaseResult has no Dialog field in the pinned snapshot, so an Apple
 # account-action dialog (payment/terms/verification, often with no numeric
 # failureType) is silently dropped and acquire fails with a bare stage name.
 # Add the field and surface the dialog in this disposable copy only.
 purchase=go/'pkg/appstore/appstore_purchase.go';text=purchase.read_text()
 old='''type purchaseResult struct {
\tFailureType     string `plist:"failureType,omitempty"`
\tCustomerMessage string `plist:"customerMessage,omitempty"`'''
 assert old in text,'purchaseResult struct not found'
 text=text.replace(old,old+'\n\tDialog          loginDialogResult `plist:"dialog,omitempty"`')
 old='''\tif res.Data.FailureType == FailureTypeTemporarilyUnavailable {'''
 assert old in text,'purchase failure branches not found'
 # Session-expired codes (2034/2042) also carry a sign-in dialog; they must
 # fall through to the ErrPasswordTokenExpired branch below so the app can
 # re-login and retry instead of treating them as account actions.
 text=text.replace(old,'''\tif (res.Data.Dialog.Message != "" || res.Data.Dialog.Explanation != "") &&
\t\tres.Data.FailureType != FailureTypePasswordTokenExpired &&
\t\tres.Data.FailureType != FailureTypeSignInRequired {
\t\treturn NewErrorWithMetadata(errors.New("account action required"), res)
\t}

'''+old,1)
 # A stale pod from login (p<pod>-buy.itunes.apple.com) can answer buyProduct
 # with a bare HTML 404 while the bare buy host still serves the account.
 # Retry once without the pod prefix on HTTP 404 in this disposable copy.
 old='''\treq := t.purchaseRequest(acc, app, acc.StoreFront, guid, pricingParameters)
\tres, err := t.purchaseClient.Send(req)

\tif err != nil {
\t\treturn fmt.Errorf("request failed: %w", err)
\t}'''
 assert old in text,'purchase send not found'
 text=text.replace(old,old.replace('''\tif err != nil {
\t\treturn fmt.Errorf("request failed: %w", err)
\t}''','''\tif err != nil {
\t\tvar unexpected *http.UnexpectedResponseError
\t\tif acc.Pod != "" && errors.As(err, &unexpected) &&
\t\t\tunexpected.StatusCode == gohttp.StatusNotFound {
\t\t\tacc.Pod = ""
\t\t\tif retryErr := t.purchaseWithParams(acc, app, guid, pricingParameters); retryErr != nil {
\t\t\t\treturn fmt.Errorf("podless-retry: %w", retryErr)
\t\t\t}
\t\t\treturn nil
\t\t}
\t\treturn fmt.Errorf("request failed: %w", err)
\t}'''),1)
 purchase.write_text(text)
 # Capture top-level plist key names (never values) so a purchase response
 # with no failureType/dialog/customerMessage still leaves a diagnosable
 # trail in Documents/IPADecrypt.log via the bridge diagnostic string.
 result_go=go/'pkg/http/result.go';text=result_go.read_text()
 old='''type Result[R interface{}] struct {
\tStatusCode int
\tHeaders    map[string]string
\tData       R
}'''
 assert old in text,'http Result struct not found'
 result_go.write_text(text.replace(old,old.replace('\tData       R','\tRawKeys    []string\n\tData       R')))
 client_go=go/'pkg/http/client.go';text=client_go.read_text()
 old='\t_, err = plist.Unmarshal(normalizedBody, &data)'
 assert old in text,'plist unmarshal not found'
 inject='\tvar rawTop map[string]interface{}\n\trawKeys := []string{}\n\tif _, e := plist.Unmarshal(normalizedBody, &rawTop); e == nil {\n\t\tfor k := range rawTop { rawKeys = append(rawKeys, k) }\n\t}\n'
 text=text.replace(old,inject+old,1)
 # Anchor on the XML unmarshal error branch: the bare Result return also
 # appears in handleRawResponse/handleJSONResponse earlier in the file, and
 # rawKeys is only defined in handleXMLResponse.
 old='''\t\treturn Result[R]{}, fmt.Errorf("failed to unmarshal xml: %w", err)
\t}

\treturn Result[R]{
\t\tStatusCode: res.StatusCode,
\t\tHeaders:    responseHeaders(res),
\t\tData:       data,
\t}, nil'''
 assert old in text,'xml result return not found'
 client_go.write_text(text.replace(old,old.replace('\t\tData:       data,','\t\tRawKeys:    rawKeys,\n\t\tData:       data,'),1))
 if not (go/'internal/store/profile/data_generated.go').exists():
  # The precomputed Store profile is excluded from the source export; regenerate
  # it in this disposable copy from the pinned Apple restore image. The guest
  # runs under a per-instruction Go hook, so on x86 hosts emulating arm64 a
  # single bootstrap call can exceed the 30s wall-clock bound while staying
  # well within the instruction bound; relax only the time bound in the copy
  # and keep the 20M instruction cap as the termination guard.
  vm=go/'internal/store/profilegen/vm.go';text=vm.read_text()
  old='StartBounded(entry, bootReturn, 30*time.Second, 20_000_000)'
  assert old in text,'profilegen timeout call not found'
  vm.write_text(text.replace(old,'StartBounded(entry, bootReturn, 600*time.Second, 20_000_000)'))
  run('go','run','./internal/store/profilegen/cmd/profilegen',cwd=go)
 run('go','test','-run','^(TestSAPFailureStages|TestBundledAssetFailureStages|TestIOSAcquireDiagnostics|TestAcquireDialogDiagnostics|TestAcquireDeepDiagnostics|TestAcquireHTTP404Diagnostics)$','./ipalabbridge',cwd=go)
 with tarfile.open(BASE/'Tools/ipatool/unicorn/unicorn-2.1.4.tgz') as t:t.extractall(w,filter='data')
 unicorn=w/'unicorn-2.1.4';run(sys.executable,ROOT/'scripts/prepare-unicorn-ios.py',unicorn,'--engine',a.engine)
 # Unicorn's CMake probes the host compiler without our -target flag, so on an
 # x86_64 build host it adds -m64/-mcx16, which clang rejects for arm64 iOS.
 # The TCI patch already forces the tci backend; drop the x86 host flags in
 # this disposable copy (the target here is always arm64 iOS).
 cmakelists=unicorn/'CMakeLists.txt';text=cmakelists.read_text()
 assert 'set(UNICORN_CFLAGS -m64 -mcx16)' in text,'unicorn host flags not found'
 cmakelists.write_text(text.replace('set(UNICORN_CFLAGS -m64 -mcx16)','set(UNICORN_CFLAGS)').replace(' -m64")','")'))
 # Likewise qemu/configure adds -arch x86_64 to QEMU_CFLAGS/QEMU_LDFLAGS on
 # an x86_64 Darwin host; that leaks into the arm64 iOS compile after our
 # -target flag and breaks sys/mman.h declarations (mprotect/PROT_*).
 # Drop it in this disposable copy too.
 configure=unicorn/'qemu/configure';text=configure.read_text()
 assert 'QEMU_CFLAGS="-arch x86_64 $QEMU_CFLAGS"' in text,'unicorn configure arch flags not found'
 configure.write_text(text.replace('QEMU_CFLAGS="-arch x86_64 $QEMU_CFLAGS"','QEMU_CFLAGS="$QEMU_CFLAGS"').replace('QEMU_LDFLAGS="-arch x86_64 $QEMU_LDFLAGS"','QEMU_LDFLAGS="$QEMU_LDFLAGS"'))
 # Unicorn's CMakeLists also forces CMAKE_OSX_ARCHITECTURES="x86_64;arm64"
 # on APPLE hosts (unless ARCHFLAGS is set), overriding our arm64 cache value
 # and adding -arch x86_64 to every compile; against the iPhoneOS sysroot
 # that hides sys/mman.h declarations (mprotect/PROT_*). Force arm64 only.
 text=cmakelists.read_text()
 assert 'set(CMAKE_OSX_ARCHITECTURES "x86_64;arm64")' in text,'unicorn osx architectures not found'
 text=text.replace('set(CMAKE_OSX_ARCHITECTURES "x86_64;arm64")','set(CMAKE_OSX_ARCHITECTURES "arm64")')
 # Unicorn passes only -isysroot (not our -target) to qemu/configure probes.
 # On an x86_64 host those probes compile x86_64 against the arm64 iPhoneOS
 # sysroot and fail, so configure bails as "bogus OS" before writing
 # config-host.mak; config-host.h then lacks CONFIG_POSIX/CONFIG_DARWIN and
 # osdep.h never includes sys/mman.h (mprotect/PROT_* undeclared). Forward
 # CMAKE_C_FLAGS (which carries -target arm64-apple-ios15.0) to configure.
 old='set (EXTRA_CFLAGS "${EXTRA_CFLAGS} -isysroot ${CMAKE_OSX_SYSROOT} ")'
 assert old in text,'unicorn extra cflags sysroot not found'
 text=text.replace(old,'set (EXTRA_CFLAGS "${EXTRA_CFLAGS} -isysroot ${CMAKE_OSX_SYSROOT} ${CMAKE_C_FLAGS} ")')
 cmakelists.write_text(text)
 auth_options=[];go_options=[]
 for sdk,target in [('iphoneos','arm64-apple-ios15.0'),('iphonesimulator','arm64-apple-ios15.0-simulator')]:
  dest=w/sdk;dest.mkdir(exist_ok=True)
  flags=['-G','Ninja','-DCMAKE_SYSTEM_NAME=iOS',f'-DCMAKE_OSX_SYSROOT={sdk}','-DCMAKE_OSX_ARCHITECTURES=arm64','-DCMAKE_OSX_DEPLOYMENT_TARGET=15.0','-DCMAKE_BUILD_TYPE=Release','-DBUILD_SHARED_LIBS=OFF']
  run('cmake','-S',mb,'-B',dest/'mb',*flags,'-DENABLE_TESTING=OFF','-DENABLE_PROGRAMS=OFF','-DUSE_SHARED_MBEDTLS_LIBRARY=OFF',f'-DCMAKE_INSTALL_PREFIX={dest}/mb-install')
  run('cmake','--build',dest/'mb','--target','install','-j6')
  run('cmake','-S',SOURCE/'libzip','-B',dest/'zip',*flags,'-DENABLE_COMMONCRYPTO=OFF','-DENABLE_GNUTLS=OFF','-DENABLE_MBEDTLS=OFF','-DENABLE_OPENSSL=OFF','-DENABLE_BZIP2=OFF','-DENABLE_LZMA=OFF','-DENABLE_ZSTD=OFF','-DBUILD_TOOLS=OFF','-DBUILD_REGRESS=OFF','-DBUILD_EXAMPLES=OFF','-DBUILD_DOC=OFF',f'-DCMAKE_INSTALL_PREFIX={dest}/zip-install')
  run('cmake','--build',dest/'zip','--target','install','-j6')
  prefix=f'{dest}/mb-install;{dest}/zip-install;{jsonconfig}'
  run('cmake','-S',SOURCE/'AppleAuth','-B',dest/'auth',*flags,'-DAPPLE_AUTH_WITH_CLIENT=ON','-DAPPLE_AUTH_WITH_CURL=OFF','-DAPPLE_AUTH_WITH_TESTFLIGHT=ON','-DAPPLE_AUTH_BUILD_EXAMPLES=OFF',f'-DFETCHCONTENT_SOURCE_DIR_LZFSE={SOURCE}/lzfse',f'-DCMAKE_PREFIX_PATH={prefix}',f'-DCMAKE_FIND_ROOT_PATH={prefix}')
  run('cmake','--build',dest/'auth','-j6')
  archives=[dest/'auth/libapple_auth.a',dest/'auth/libapple_auth_client.a',dest/'auth/_deps/lzfse-build/liblzfse.a',dest/'zip-install/lib/libzip.a']+list((dest/'mb-install/lib').glob('*.a'))
  run('xcrun','libtool','-static','-o',dest/'libapple_auth.a',*archives)
  headers=dest/'headers';shutil.copytree(SOURCE/'AppleAuth/include',headers);shutil.copytree(dest/'auth/include',headers,dirs_exist_ok=True)
  (headers/'module.modulemap').write_text('module apple_auth { header "apple_auth/client_c_api.h" export * }\n')
  auth_options+=['-library',dest/'libapple_auth.a','-headers',headers]
  sdkroot=subprocess.check_output(['xcrun','--sdk',sdk,'--show-sdk-path'],text=True).strip();cc=subprocess.check_output(['xcrun','--sdk',sdk,'--find','clang'],text=True).strip()
  env=dict(os.environ,SDKROOT=sdkroot,CC=cc,CGO_CFLAGS=f'-target {target} -isysroot {sdkroot}',CGO_LDFLAGS=f'-target {target} -isysroot {sdkroot}',CGO_ENABLED='1',GOOS='ios',GOARCH='arm64')
  # qemu/configure probes __int128 with the host compiler plus the iPhoneOS
  # sysroot; on an x86_64 host that probe fails, CONFIG_INT128 stays unset,
  # and int128.h then typedefs the struct over clang's builtin __int128_t.
  # The arm64 iOS target always has __int128, so define it explicitly.
  # CONFIG_POSIX/CONFIG_DARWIN likewise: define explicitly as a belt-and-
  # braces in case configure still fails to emit them on an x86_64 host
  # (identical redefinition if config-host.h already defines them).
  # CONFIG_POSIX_MEMALIGN too: without it oslib-posix.c falls back to the
  # non-Darwin memalign(), which is undeclared against the iOS sysroot;
  # iOS has posix_memalign.
  # Unicorn forwards CMAKE_OSX_SYSROOT verbatim into qemu/configure probes
  # as -isysroot <value>; the bare SDK name ('iphoneos') is not a path, so
  # probes find no headers and configure bails with 'cc does not work',
  # leaving config-target.h ungenerated. Pass the resolved SDK path here.
  unicorn_flags=[f'-DCMAKE_OSX_SYSROOT={sdkroot}' if f.startswith('-DCMAKE_OSX_SYSROOT=') else f for f in flags]
  run('cmake','-S',unicorn,'-B',dest/'unicorn',*unicorn_flags,f'-DCMAKE_C_FLAGS=-target {target} -DCONFIG_INT128=1 -DCONFIG_POSIX=1 -DCONFIG_DARWIN=1 -DCONFIG_POSIX_MEMALIGN=1','-DUNICORN_ARCH=aarch64','-DUNICORN_BUILD_TESTS=OFF','-DUNICORN_INSTALL=OFF')
  # On x86_64 hosts qemu/configure (run by Unicorn's CMake, result unchecked)
  # still bails before writing aarch64-softmmu/config-target.mak even with a
  # resolved sysroot, so config-target.h is missing and every softmmu file
  # fails. Surface config.log for diagnosis and generate the two config
  # headers ourselves; the target is always aarch64 softmmu on Darwin/iOS.
  config_target=dest/'unicorn/aarch64-softmmu/config-target.h'
  if not config_target.exists():
   log=dest/'unicorn/config.log'
   if log.exists():
    for line in log.read_text(errors='replace').splitlines()[-40:]:
     print('error: unicorn-config.log: '+line,flush=True)
   config_target.parent.mkdir(parents=True,exist_ok=True)
   # TARGET_ARM is required too: TARGET_PAGE_BITS expands to uc->... and the
   # local `uc` declarations are guarded by #ifdef TARGET_ARM.
   config_target.write_text('#define TARGET_AARCH64 1\n#define TARGET_ARM 1\n#define TARGET_NAME "aarch64"\n#define TARGET_BASE_ARCH "arm"\n#define TARGET_ABI_DIR "aarch64"\n#define HOST_VARIANT_DIR "darwin"\n#define CONFIG_SOFTMMU 1\n')
   config_host=dest/'unicorn/config-host.h'
   if not config_host.exists() or config_host.stat().st_size==0:
    config_host.write_text('#define CONFIG_POSIX 1\n#define CONFIG_DARWIN 1\n#define CONFIG_BSD 1\n#define CONFIG_TCG 1\n#define CONFIG_INT128 1\n#define CONFIG_POSIX_MEMALIGN 1\n#define CONFIG_MADVISE 1\n#define CONFIG_STATIC_ASSERT 1\n')
  run('cmake','--build',dest/'unicorn','-j6')
  run('go','build','-trimpath','-ldflags=-s -w','-buildmode=c-archive','-o',dest/'libipatool-go.a','./ipalabbridge',cwd=go,env=env)
  run('xcrun','libtool','-static','-o',dest/'libipatool.a',dest/'libipatool-go.a',dest/'unicorn/libunicorn.a')
  go_options+=['-library',dest/'libipatool.a']
 for relative,options in [('Vendor/AppleAuth/Artifacts/apple_auth.xcframework',auth_options),('Vendor/IPAToolCore/IPAToolCore.xcframework',go_options)]:
  artifact=BASE/relative
  if artifact.exists():shutil.rmtree(artifact)
  artifact.parent.mkdir(parents=True,exist_ok=True)
  run('xcodebuild','-create-xcframework',*options,'-output',artifact)
 print('iOS device and simulator native libraries rebuilt from locked snapshots')
 if os.environ.get('IPA_SKIP_APP_BUILD')!='1':
  # Build the app here too so xcodebuild failures surface through run()'s
  # ::error:: annotation (the workflow's own xcodebuild step only reports
  # exit code 65 in annotations). Same SYMROOT/OBJROOT as the workflow, so
  # its step reuses this build when it succeeds.
  run('xcodebuild','-project',ROOT/'apps/ios/IPALab.xcodeproj','-target','IPALab',
      '-configuration','Release','-sdk','iphoneos',
      f'SYMROOT={ROOT}/.build-work/ios/Build/Products',
      f'OBJROOT={ROOT}/.build-work/ios/Build/Intermediates',
      'CODE_SIGNING_ALLOWED=NO','CODE_SIGNING_REQUIRED=NO','build')
if __name__=='__main__':main()
