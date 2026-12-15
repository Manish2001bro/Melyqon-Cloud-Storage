Pod::Spec.new do |s|
  s.name             = 'melyqon_core'
  s.version          = '1.0.0'
  s.summary          = 'Runs the Melyqon Go engine on iOS.'
  s.homepage         = 'https://melyqon.com'
  s.license          = { :type => 'Proprietary' }
  s.author           = { 'Melyqon' => 'dev@melyqon.com' }
  s.source           = { :path => '.' }
  s.source_files     = 'Classes/**/*'
  s.dependency 'Flutter'
  s.platform         = :ios, '15.0'
  s.vendored_frameworks = 'Frameworks/Melyqonmobile.xcframework'
  s.swift_version    = '5.0'
end
