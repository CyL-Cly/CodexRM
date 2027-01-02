#include "json_mini.h"
#include <cassert>
#include <cstdio>

static void reject(std::string_view input) {
    try { (void)Json::parse(input); }
    catch (const std::invalid_argument&) { return; }
    assert(false && "accepted invalid JSON");
}

int main() {
    const auto message = Json::parse(R"( {"id":9007199254740993,"text":"中\u6587\ud83d\ude80","list":[null, -1.25E+03,true,false,[],{}],"esc":"\b\f\n\r\t\\\/\""} )");
    assert(message["text"].str() == u8"中文🚀");
    assert(message["esc"].str() == "\b\f\n\r\t\\/\"");
    assert(message["id"].dump() == "9007199254740993");
    assert(message["id"].integer(-1) == -1);
    assert(Json(0xffffffffUL).dump() == "4294967295"); // Full unsigned Windows process exit code.
    assert(message["list"].dump() == "[null,-1.25E+03,true,false,[],{}]");
    assert(Json::parse(message.dump()).dump() == message.dump());
    const Json built = Json::Object{{"ok", true}, {"n", -5}, {"str", std::string("a\0b", 3)}};
    const auto decoded = Json::parse(built.dump());
    assert(decoded["ok"].boolean() && decoded["n"].integer() == -5);
    assert(decoded["str"].str().size() == 3 && decoded["missing"].dump() == "null");
    for (auto s : {"", "[", "[1,]", "[1 2]", "{x:1}", "{\"x\":0,\"x\":1}", "true false",
                   "nullx", "0.", "-01", "00", "+1", "1e", "-.5", "NaN", "1e+-3",
                   "\"\n\"", "\"\\", "\"\\x\"", "\"\\u12x4\"", "\"\\udc00\"",
                   "\"\\ud800\\u1234\"", "\"\xc0\x80\"", "\"\xed\xa0\x80\"",
                   "\"\xf4\x90\x80\x80\"", "\"\xe2\x82\""}) reject(s);
    reject(std::string(70, '[') + std::string(70, ']'));
    std::puts("json_mini: PASS");
}
