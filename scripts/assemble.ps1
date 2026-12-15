# Windows PowerShell version of assemble.sh
param([Parameter(Mandatory)]$Src, [Parameter(Mandatory)]$Overlay, $Out = "melyqon-cloud-storage")
$tmp = Join-Path $env:TEMP ("mq" + [guid]::NewGuid())
Expand-Archive $Src "$tmp\src"
$root = (Get-ChildItem "$tmp\src" -Directory | Select-Object -First 1).FullName
if (Test-Path $Out) { Remove-Item -Recurse -Force $Out }
Move-Item $root $Out
Expand-Archive $Overlay $Out -Force
Remove-Item "$Out\.github\workflows\build.yml","$Out\.github\workflows\update-flake.yml" -ErrorAction SilentlyContinue
@"
app/build/
app/.dart_tool/
app/android/
app/ios/
app/macos/
app/windows/
app/linux/
app/pubspec.lock
app/packages/melyqon_core/android/libs/*.aar
app/packages/melyqon_core/ios/Frameworks/
dist/
"@ | Add-Content "$Out\.gitignore"
Push-Location $Out; git init -q; git add -A; git -c user.name=Melyqon -c user.email=dev@melyqon.com commit -qm "Melyqon Cloud Storage: initial import"; Pop-Location
Write-Host "Ready: $Out"
