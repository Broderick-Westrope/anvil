import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers

func srgb(_ hex: UInt32) -> CGColor {
    CGColor(
        srgbRed: CGFloat((hex >> 16) & 0xff) / 255,
        green: CGFloat((hex >> 8) & 0xff) / 255,
        blue: CGFloat(hex & 0xff) / 255,
        alpha: 1)
}

let size = 1024
let space = CGColorSpace(name: CGColorSpace.sRGB)!
let ctx = CGContext(
    data: nil, width: size, height: size, bitsPerComponent: 8, bytesPerRow: 0,
    space: space, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!

ctx.translateBy(x: 0, y: CGFloat(size))
ctx.scaleBy(x: 1, y: -1)

let body = CGRect(x: 100, y: 100, width: 824, height: 824)
let plate = CGPath(roundedRect: body, cornerWidth: 185, cornerHeight: 185, transform: nil)
ctx.addPath(plate)
ctx.setFillColor(srgb(0x181b1f))
ctx.fillPath()
ctx.addPath(plate)
ctx.setStrokeColor(srgb(0x2c3036))
ctx.setLineWidth(6)
ctx.strokePath()

// theme::ANVIL in src/theme.rs draws this same path as an SVG.
let mark = CGMutablePath()
mark.move(to: CGPoint(x: 0.5, y: 3))
mark.addLine(to: CGPoint(x: 14, y: 3))
mark.addLine(to: CGPoint(x: 14, y: 6))
mark.addLine(to: CGPoint(x: 11.5, y: 6))
mark.addQuadCurve(to: CGPoint(x: 10.5, y: 7.5), control: CGPoint(x: 10.5, y: 6))
mark.addLine(to: CGPoint(x: 10.5, y: 9.5))
mark.addLine(to: CGPoint(x: 12.5, y: 11.5))
mark.addLine(to: CGPoint(x: 13.5, y: 11.5))
mark.addLine(to: CGPoint(x: 13.5, y: 13.5))
mark.addLine(to: CGPoint(x: 3.5, y: 13.5))
mark.addLine(to: CGPoint(x: 3.5, y: 11.5))
mark.addLine(to: CGPoint(x: 4.5, y: 11.5))
mark.addLine(to: CGPoint(x: 6.5, y: 9.5))
mark.addLine(to: CGPoint(x: 6.5, y: 7.5))
mark.addQuadCurve(to: CGPoint(x: 5, y: 6.5), control: CGPoint(x: 6.5, y: 6.5))
mark.addQuadCurve(to: CGPoint(x: 0.5, y: 3), control: CGPoint(x: 2, y: 6.5))
mark.closeSubpath()

let scale: CGFloat = 38
ctx.translateBy(x: 512 - 7.25 * scale, y: 512 - 8.25 * scale)
ctx.scaleBy(x: scale, y: scale)
ctx.addPath(mark)
ctx.setFillColor(srgb(0xece9e1))
ctx.fillPath()

let out = URL(fileURLWithPath: CommandLine.arguments[1])
let dest = CGImageDestinationCreateWithURL(out as CFURL, UTType.png.identifier as CFString, 1, nil)!
CGImageDestinationAddImage(dest, ctx.makeImage()!, nil)
guard CGImageDestinationFinalize(dest) else { fatalError("couldn't write \(out.path)") }
