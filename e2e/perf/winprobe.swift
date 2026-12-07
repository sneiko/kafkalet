// winprobe <pid>: exits 0 as soon as the process owns an on-screen window
// (CGWindowList; needs no accessibility permission), prints the elapsed ms.
// Exits 1 after 30s.
import CoreGraphics
import Foundation

let pid = Int32(CommandLine.arguments[1])!
let start = Date()
while Date().timeIntervalSince(start) < 30 {
    let list = CGWindowListCopyWindowInfo([.optionOnScreenOnly], kCGNullWindowID) as? [[String: Any]] ?? []
    for w in list where (w[kCGWindowOwnerPID as String] as? Int32) == pid {
        let b = w[kCGWindowBounds as String] as? [String: Any]
        if let h = b?["Height"] as? Double, h > 100 {
            print(Int(Date().timeIntervalSince(start) * 1000))
            exit(0)
        }
    }
    usleep(5_000)
}
exit(1)
