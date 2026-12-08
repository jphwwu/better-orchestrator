// Prints the CGWindowID of the frontmost on-screen window owned by the given app.
import CoreGraphics
import Foundation

let owner = CommandLine.arguments.dropFirst().first ?? "iTerm2"
let options: CGWindowListOption = [.optionOnScreenOnly, .excludeDesktopElements]
guard let windows = CGWindowListCopyWindowInfo(options, kCGNullWindowID) as? [[String: Any]] else {
    exit(1)
}
for window in windows {
    guard window[kCGWindowOwnerName as String] as? String == owner,
          window[kCGWindowLayer as String] as? Int == 0,
          let number = window[kCGWindowNumber as String] as? Int else {
        continue
    }
    print(number)
    exit(0)
}
exit(1)
