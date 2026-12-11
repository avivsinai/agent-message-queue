#!/usr/bin/env ruby
# Execute the workflow's real first-step ref guard against dispatch inputs.

require "open3"
require "tmpdir"
require "yaml"

workflow = YAML.safe_load(File.read(ARGV.fetch(0)), permitted_classes: [], aliases: false)
steps = workflow.fetch("jobs").fetch("publish").fetch("steps")
guard = steps.first
abort "workflow ref guard is not the first publish step" unless guard["name"] == "Require current workflow tooling"
expected_env = {
  "REF_TYPE" => "${{ github.ref_type }}",
  "REF_NAME" => "${{ github.ref_name }}",
  "DEFAULT_BRANCH" => "${{ github.event.repository.default_branch }}",
}
abort "workflow ref guard lost its GitHub ref inputs" unless guard["env"] == expected_env

[
  ["default", "branch", "main", 0],
  ["tag", "tag", "v0.251.0", 1],
  ["topic", "branch", "fix/old-tooling", 1],
].each do |name, ref_type, ref_name, expected|
  env = {
    "REF_TYPE" => ref_type,
    "REF_NAME" => ref_name,
    "DEFAULT_BRANCH" => "main",
    "PATH" => "/usr/bin:/bin",
  }
  stdout, stderr, status = Open3.capture3(env, "bash", "-euo", "pipefail", "-c", guard.fetch("run"))
  abort "#{name} workflow ref returned #{status.exitstatus}, want #{expected}: #{stderr}" unless status.exitstatus == expected
  abort "#{name} refusal does not name the selected ref: #{stdout}" if expected == 1 && !stdout.include?(ref_name)
end

version = steps[1]
abort "tag input is not validated before checkout" unless version["name"] == "Resolve version from tag"
abort "tag input is interpolated into shell" unless version.dig("env", "INPUT_TAG") == "${{ inputs.tag }}"
abort "version output is missing" unless version["id"] == "version"
first_credential = steps.index { |step| step["name"] == "Configure skild auth" }
abort "tag validation does not precede credentials" unless first_credential && first_credential > 1

[
  ["stable", "v0.251.0", 0, "0.251.0"],
  ["missing prefix", "0.251.0", 1, nil],
  ["invalid", "typo", 1, nil],
  ["injection", "v0.251.0; echo injected", 1, nil],
].each do |name, tag, expected, output|
  Dir.mktmpdir("skill-tag-") do |dir|
    output_path = File.join(dir, "github-output")
    env = {"INPUT_TAG" => tag, "PATH" => "/usr/bin:/bin", "GITHUB_OUTPUT" => output_path}
    _stdout, stderr, status = Open3.capture3(env, "bash", "-euo", "pipefail", "-c", version.fetch("run"))
    abort "#{name} tag returned #{status.exitstatus}, want #{expected}: #{stderr}" unless status.exitstatus == expected
    abort "#{name} tag did not name the input error" if expected == 1 && !stderr.include?("ERROR: tag must be vX.Y.Z")
    expected_output = output ? "version=#{output}\n" : ""
    actual_output = File.exist?(output_path) ? File.read(output_path) : ""
    abort "#{name} tag wrote #{actual_output.inspect}, want #{expected_output.inspect}" unless actual_output == expected_output
  end
end
